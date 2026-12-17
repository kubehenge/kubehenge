package appliance

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	talosconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const (
	interfaceNamespace = "kubehenge-system"
	interfaceAccount   = "kubehenge-interface"
)

const (
	interfaceTokenLifetime   = 30 * 24 * time.Hour
	interfaceTokenRenewAfter = 24 * time.Hour
	interfaceTokenCheckEvery = time.Hour
)

func CredentialsExpire(kubeconfig, talos []byte) time.Time {
	var certs [][]byte
	if cfg, err := clientcmd.Load(kubeconfig); err == nil {
		for _, auth := range cfg.AuthInfos {
			certs = append(certs, auth.ClientCertificateData)
		}
	}
	if cfg, err := talosconfig.FromBytes(talos); err == nil {
		for _, c := range cfg.Contexts {
			if crt, err := base64.StdEncoding.DecodeString(c.Crt); err == nil {
				certs = append(certs, crt)
			}
		}
	}
	var first time.Time
	for _, data := range certs {
		block, _ := pem.Decode(data)
		if block == nil {
			continue
		}
		if cert, err := x509.ParseCertificate(block.Bytes); err == nil && (first.IsZero() || cert.NotAfter.Before(first)) {
			first = cert.NotAfter
		}
	}
	return first
}

const (
	tokenPoll    = 2 * time.Second
	tokenTimeout = 5 * time.Minute
)

func (a *Appliance) TokenPath() string { return filepath.Join(a.Dir, "interface.token") }

func InterfaceKubeconfig(ctx context.Context, admin []byte, endpoint, tokenFile string) ([]byte, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(admin)
	if err != nil {
		return nil, fmt.Errorf("the admin kubeconfig: %w", err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("a client for the management cluster: %w", err)
	}
	return kubeconfigWithToken(ctx, kube, cfg.CAData, endpoint, tokenFile)
}

func kubeconfigWithToken(ctx context.Context, kube kubernetes.Interface, ca []byte, endpoint, tokenFile string) ([]byte, error) {
	if len(ca) == 0 {
		return nil, errors.New("the admin kubeconfig names no CA of the management cluster")
	}
	var token string
	var last error
	err := wait.PollUntilContextTimeout(ctx, tokenPoll, tokenTimeout, true, func(ctx context.Context) (bool, error) {
		token, last = requestInterfaceToken(ctx, kube)
		return last == nil, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", err, last)
	}
	// A file rather than the token itself: client-go reads it again as the interface renews it.
	if err = WriteFileAtomic(tokenFile, []byte(token)); err != nil {
		return nil, err
	}
	out := clientcmdapi.NewConfig()
	out.Clusters["management"] = &clientcmdapi.Cluster{Server: endpoint, CertificateAuthorityData: ca}
	out.AuthInfos[interfaceAccount] = &clientcmdapi.AuthInfo{TokenFile: tokenFile}
	out.Contexts["management"] = &clientcmdapi.Context{Cluster: "management", AuthInfo: interfaceAccount}
	out.CurrentContext = "management"
	raw, err := clientcmd.Write(*out)
	if err != nil {
		return nil, fmt.Errorf("encoding the interface's kubeconfig: %w", err)
	}
	return raw, nil
}

func requestInterfaceToken(ctx context.Context, kube kubernetes.Interface) (string, error) {
	seconds := int64(interfaceTokenLifetime / time.Second)
	req := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &seconds}}
	got, err := kube.CoreV1().ServiceAccounts(interfaceNamespace).CreateToken(ctx, interfaceAccount, req, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("asking for a token of %s/%s: %w", interfaceNamespace, interfaceAccount, err)
	}
	if got.Status.Token == "" {
		return "", fmt.Errorf("the management cluster gave %s/%s an empty token", interfaceNamespace, interfaceAccount)
	}
	return got.Status.Token, nil
}

func (a *Appliance) RenewInterfaceToken(ctx context.Context) {
	t := time.NewTicker(interfaceTokenCheckEvery)
	defer t.Stop()
	for {
		if err := a.renewTokenWhenDue(ctx, time.Now(), nil); err != nil {
			a.Log.Error("renewing the interface's token for the management cluster", "error", err)
		}
		if err := a.renewEtcdBackupWhenDue(ctx, time.Now()); err != nil {
			a.Log.Error("renewing the etcd backups' talosconfig", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Appliance) interfaceClient() (*kubernetes.Clientset, error) {
	kubeconfig, err := os.ReadFile(a.KubeconfigPath())
	if err != nil {
		return nil, fmt.Errorf("the interface's kubeconfig: %w", err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("the interface's kubeconfig: %w", err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("a client for the management cluster: %w", err)
	}
	return kube, nil
}

func (a *Appliance) renewTokenWhenDue(ctx context.Context, now time.Time, kube kubernetes.Interface) error {
	if !a.Ready() {
		return nil
	}
	if current, err := os.ReadFile(a.TokenPath()); err == nil && !tokenDue(string(current), now) {
		return nil
	}
	if kube == nil {
		var err error
		if kube, err = a.interfaceClient(); err != nil {
			return err
		}
	}
	token, err := requestInterfaceToken(ctx, kube)
	if apierrors.IsUnauthorized(err) {
		return fmt.Errorf("%w. The token ran out while the appliance was off. Apply the management cluster again on the Administration page", err)
	}
	if err != nil {
		return err
	}
	return WriteFileAtomic(a.TokenPath(), []byte(token))
}

func tokenDue(token string, now time.Time) bool {
	issued, expires, ok := tokenTimes(token)
	if !ok {
		return true
	}
	return now.Sub(issued) >= min(interfaceTokenRenewAfter, expires.Sub(issued)/halves)
}

const halves = 2

const jwtParts = 3

func tokenTimes(token string) (time.Time, time.Time, bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != jwtParts {
		return time.Time{}, time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	var claims struct {
		IssuedAt  int64 `json:"iat"`
		ExpiresAt int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.IssuedAt == 0 || claims.ExpiresAt <= claims.IssuedAt {
		return time.Time{}, time.Time{}, false
	}
	return time.Unix(claims.IssuedAt, 0), time.Unix(claims.ExpiresAt, 0), true
}
