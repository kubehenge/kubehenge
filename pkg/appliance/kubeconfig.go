package appliance

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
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
	interfaceTokenRetry      = time.Minute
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
	var token, talos changedError
	for {
		delay := interfaceTokenCheckEvery
		err := a.renewTokenWhenDue(ctx, time.Now(), nil)
		if err != nil {
			delay = interfaceTokenRetry
		}
		token.log(ctx, a.Log, "renewing the interface's token for the management cluster", err)
		talos.log(ctx, a.Log, "renewing the etcd backups' talosconfig", a.renewEtcdBackupWhenDue(ctx, time.Now()))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

type changedError string

func (c *changedError) log(ctx context.Context, log *slog.Logger, msg string, err error) {
	if err == nil {
		*c = ""
		return
	}
	if ctx.Err() != nil {
		return
	}
	level := slog.LevelDebug
	if got := changedError(err.Error()); got != *c {
		*c, level = got, slog.LevelError
	}
	log.Log(ctx, level, msg, "error", err)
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
	if kube == nil {
		var err error
		if kube, err = a.interfaceClient(); err != nil {
			return err
		}
	}
	if current, err := os.ReadFile(a.TokenPath()); err == nil && !tokenDue(string(current), now) {
		switch err = ReadInterfaceAccount(ctx, kube); {
		case apierrors.IsUnauthorized(err):
		case apierrors.IsForbidden(err), apierrors.IsNotFound(err):
			return nil
		default:
			return err
		}
	}
	token, err := requestInterfaceToken(ctx, kube)
	if apierrors.IsUnauthorized(err) {
		if a.PassphraseNeeded() {
			return fmt.Errorf("%w. The cluster refused the token. Reconnect on the web interface with the state passphrase", err)
		}
		return a.Reconnect(ctx, "")
	}
	if err != nil {
		return err
	}
	return WriteFileAtomic(a.TokenPath(), []byte(token))
}

func (a *Appliance) Reconnect(ctx context.Context, passphrase string) error {
	admin, err := a.Credential(ctx, passphrase, "kubeconfig")
	if err != nil {
		return err
	}
	kube, err := a.managementClient(admin)
	if err != nil {
		return err
	}
	token, err := requestInterfaceToken(ctx, kube)
	if err != nil {
		return err
	}
	return WriteFileAtomic(a.TokenPath(), []byte(token))
}

func ReadInterfaceAccount(ctx context.Context, kube kubernetes.Interface) error {
	_, err := kube.CoreV1().ServiceAccounts(interfaceNamespace).Get(ctx, interfaceAccount, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading %s/%s: %w", interfaceNamespace, interfaceAccount, err)
	}
	return nil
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
