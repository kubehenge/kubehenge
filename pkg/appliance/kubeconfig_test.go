package appliance

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"
)

// serviceAccountToken stands for a token the API server issued at issued. It lasts life.
func serviceAccountToken(issued time.Time, life time.Duration) string {
	claims := fmt.Sprintf(`{"iat":%d,"exp":%d,"sub":"system:serviceaccount:%s:%s"}`,
		issued.Unix(), issued.Add(life).Unix(), interfaceNamespace, interfaceAccount)
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".signature"
}

// tokenIssuer is the management cluster's TokenRequest API: it makes tokens of the interface's
// account as of now, or refuses with refuse when set.
type tokenIssuer struct {
	mu     sync.Mutex
	now    time.Time
	refuse error
	asked  []int64
}

func (i *tokenIssuer) client() *fake.Clientset {
	kube := fake.NewClientset()
	kube.PrependReactor("create", "serviceaccounts", func(a k8stesting.Action) (bool, runtime.Object, error) {
		create, ok := a.(k8stesting.CreateActionImpl)
		req, isToken := create.GetObject().(*authenticationv1.TokenRequest)
		if !ok || !isToken || a.GetSubresource() != "token" || a.GetNamespace() != interfaceNamespace || create.Name != interfaceAccount {
			return true, nil, errors.New("not a token request for the interface's account")
		}
		i.mu.Lock()
		defer i.mu.Unlock()
		if i.refuse != nil {
			return true, nil, i.refuse
		}
		i.asked = append(i.asked, *req.Spec.ExpirationSeconds)
		life := time.Duration(*req.Spec.ExpirationSeconds) * time.Second
		return true, &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{Token: serviceAccountToken(i.now, life)}}, nil
	})
	return kube
}

func (i *tokenIssuer) requests() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.asked)
}

func TestInterfaceKubeconfigReadsAnExpiringTokenFromAFile(t *testing.T) {
	t.Parallel()
	issuer := &tokenIssuer{now: time.Now()}
	tokenFile := filepath.Join(t.TempDir(), "interface.token")
	raw, err := kubeconfigWithToken(t.Context(), issuer.client(), []byte("CA"), "https://192.0.2.10:6443", tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "header.") {
		t.Fatalf("the kubeconfig holds the token itself:\n%s", raw)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenFile) //nolint:gosec // the test's own temporary file
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BearerTokenFile != tokenFile || cfg.BearerToken != string(token) || string(cfg.CAData) != "CA" || cfg.Host != "https://192.0.2.10:6443" {
		t.Fatalf("config = %+v", cfg)
	}
	if issuer.asked[0] != int64(interfaceTokenLifetime/time.Second) {
		t.Fatalf("asked for a token of %ds", issuer.asked[0])
	}
	if _, err = kubeconfigWithToken(t.Context(), issuer.client(), nil, "https://192.0.2.10:6443", tokenFile); err == nil {
		t.Fatal("a kubeconfig without the management cluster's CA")
	}
}

func TestInterfaceTokenRenewal(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	a := &Appliance{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	issuer := &tokenIssuer{now: start}
	kube := issuer.client()

	// No management cluster, nothing to renew.
	if err := a.renewTokenWhenDue(t.Context(), start, kube); err != nil || issuer.requests() != 0 {
		t.Fatalf("without a management cluster: %v, %d requests", err, issuer.requests())
	}
	if err := WriteFileAtomic(a.KubeconfigPath(), []byte("kubeconfig")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(a.TokenPath(), []byte(serviceAccountToken(start, interfaceTokenLifetime))); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		after    time.Duration
		requests int
	}{
		{time.Hour, 0},
		{23 * time.Hour, 0},
		{25 * time.Hour, 1},
		{26 * time.Hour, 1},
	} {
		now := start.Add(step.after)
		issuer.mu.Lock()
		issuer.now = now
		issuer.mu.Unlock()
		if err := a.renewTokenWhenDue(t.Context(), now, kube); err != nil {
			t.Fatal(err)
		}
		if got := issuer.requests(); got != step.requests {
			t.Fatalf("after %v: %d requests, want %d", step.after, got, step.requests)
		}
	}
	raw, err := os.ReadFile(a.TokenPath())
	if err != nil {
		t.Fatal(err)
	}
	if issued, _, ok := tokenTimes(string(raw)); !ok || !issued.Equal(start.Add(25*time.Hour)) {
		t.Fatalf("the token file holds one issued %v", issued)
	}
}

// A refused token is replaced although its own dates say it still holds: the clock decides nothing.
func TestRefusedTokenIsRenewedFromTheState(t *testing.T) {
	t.Parallel()
	a := setUp(t)
	now := time.Now()
	old := serviceAccountToken(now, interfaceTokenLifetime)
	write := func() {
		t.Helper()
		if err := WriteFileAtomic(a.TokenPath(), []byte(old)); err != nil {
			t.Fatal(err)
		}
	}
	replaced := func() bool {
		raw, err := os.ReadFile(a.TokenPath())
		return err == nil && string(raw) != old
	}
	admin := &tokenIssuer{now: now.Add(time.Minute)}
	a.ManagementClient = func([]byte) (kubernetes.Interface, error) { return admin.client(), nil }
	refused := (&tokenIssuer{refuse: apierrors.NewUnauthorized("refused")}).client()
	refused.PrependReactor("get", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewUnauthorized("refused")
	})

	write()
	if err := a.renewTokenWhenDue(t.Context(), now, refused); err != nil || !replaced() || admin.requests() != 1 {
		t.Fatalf("with the kept key: %v, %d requests", err, admin.requests())
	}

	requirePassphrase(t, a)
	write()
	err := a.renewTokenWhenDue(t.Context(), now, refused)
	if err == nil || !strings.Contains(err.Error(), "Reconnect") || replaced() {
		t.Fatalf("with a required passphrase: %v", err)
	}
	if err := a.Reconnect(t.Context(), passphrase); err != nil || !replaced() {
		t.Fatalf("reconnecting: %v", err)
	}
}

// A renewal that fails is tried again every minute, without a growing wait.
func TestTokenRenewalRetriesEveryMinute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		a := &Appliance{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
		if err := WriteFileAtomic(a.KubeconfigPath(), []byte("not a kubeconfig")); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.RenewInterfaceToken(ctx)
		}()
		time.Sleep(10*time.Minute + time.Second)
		cancel()
		<-done
		if got := strings.Count(log.String(), "renewing the interface's token"); got != 11 {
			t.Errorf("%d attempts in ten minutes, want 11", got)
		}
		if got := strings.Count(log.String(), "level=ERROR"); got != 1 {
			t.Errorf("the same failure is an error %d times", got)
		}
	})
}

func TestTokenRenewalCutShortByAStopIsNoError(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	a := &Appliance{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(&log, nil))}
	if err := WriteFileAtomic(a.KubeconfigPath(), []byte("not a kubeconfig")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.RenewInterfaceToken(ctx)
	if log.Len() != 0 {
		t.Errorf("a stop during the renewal is logged:\n%s", log.String())
	}
}

func TestTokenDue(t *testing.T) {
	t.Parallel()
	issued := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		token string
		at    time.Duration
		due   bool
	}{
		{"a fresh token", serviceAccountToken(issued, interfaceTokenLifetime), time.Hour, false},
		{"a day old", serviceAccountToken(issued, interfaceTokenLifetime), interfaceTokenRenewAfter, true},
		{"a short life held by the API server, before its half", serviceAccountToken(issued, 2*time.Hour), 59 * time.Minute, false},
		{"a short life held by the API server, at its half", serviceAccountToken(issued, 2*time.Hour), time.Hour, true},
		{"not a token", "garbage", 0, true},
		{"no times", "a." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`)) + ".b", 0, true},
	} {
		if got := tokenDue(c.token, issued.Add(c.at)); got != c.due {
			t.Errorf("%s: due %v, want %v", c.name, got, c.due)
		}
	}
}

func testCertificate(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "admin"}, NotBefore: notAfter.AddDate(-1, 0, 0), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// The first of the admin kubeconfig's and talosconfig's certificates to run out counts.
func TestCredentialsExpire(t *testing.T) {
	t.Parallel()
	kubeAt := time.Date(2027, 10, 1, 0, 0, 0, 0, time.UTC)
	talosAt := time.Date(2027, 9, 1, 0, 0, 0, 0, time.UTC)
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: m, cluster: {server: "https://192.0.2.20:6443"}}]
users: [{name: admin, user: {client-certificate-data: %s, client-key-data: a2V5}}]
contexts: [{name: m, context: {cluster: m, user: admin}}]
current-context: m
`, testCertificate(t, kubeAt))
	talos := fmt.Sprintf("context: m\ncontexts:\n  m:\n    endpoints: [192.0.2.20]\n    ca: \"\"\n    crt: %s\n    key: a2V5\n", testCertificate(t, talosAt))
	if got := CredentialsExpire([]byte(kubeconfig), []byte(talos)); !got.Equal(talosAt) {
		t.Errorf("expire %v, want %v", got, talosAt)
	}
	if got := CredentialsExpire([]byte(kubeconfig), nil); !got.Equal(kubeAt) {
		t.Errorf("expire %v without a talosconfig, want %v", got, kubeAt)
	}
	if got := CredentialsExpire([]byte("admin-kubeconfig"), nil); !got.IsZero() {
		t.Errorf("expire %v of no certificate", got)
	}
}
