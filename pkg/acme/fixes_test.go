package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/challenge"
)

func storeAccount(t *testing.T, m *Manager, directory string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(account{Directory: directory, Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.store.write(accountFile, raw); err != nil {
		t.Fatal(err)
	}
}

// The account holds the contact and the binding, so a changed one needs a new account.
func TestANewEmailOrBindingDropsTheStoredAccount(t *testing.T) {
	t.Parallel()
	m := newManager(t, t.TempDir())
	req := &Request{Directory: DirectoryLetsEncryptStaging, Proof: ProofHTTP, Email: "a@example.org"}
	v, err := m.Save(req)
	if err != nil {
		t.Fatal(err)
	}
	storeAccount(t, m, v.Directory)
	if _, err = m.Save(req); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.readAccount(); !ok {
		t.Fatal("saving the same setting dropped the account")
	}
	req.Email = "b@example.org"
	if _, err = m.Save(req); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.readAccount(); ok {
		t.Error("a new email kept the account")
	}
	storeAccount(t, m, v.Directory)
	req.ExternalAccountBinding = &Binding{KeyID: "kid", HMACKey: "aG1hYw"}
	if _, err = m.Save(req); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.readAccount(); ok {
		t.Error("a new binding kept the account")
	}
	storeAccount(t, m, v.Directory)
	req.ExternalAccountBinding = &Binding{KeyID: "kid", HMACKey: "b3RoZXI"}
	if _, err = m.Save(req); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.readAccount(); ok {
		t.Error("a new HMAC key kept the account")
	}
}

type recordingProvider struct {
	fakeProvider

	cleanUpErr error
}

func (p *recordingProvider) CleanUp(ctx context.Context, _, _, _ string) error {
	p.cleanUpErr = ctx.Err()
	return nil
}

type slowProvider struct{ recordingProvider }

func (*slowProvider) Timeout() (time.Duration, time.Duration) { return time.Hour, time.Minute }

// Lego cleans up with its order's context, which is done when the order was cancelled.
func TestCleanUpRunsOnAContextTheOrderDoesNotCancel(t *testing.T) {
	t.Parallel()
	inner := &slowProvider{}
	p := cleansUp(inner)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.CleanUp(ctx, "example.org", "t", "k"); err != nil || inner.cleanUpErr != nil {
		t.Errorf("CleanUp gave %v and its provider saw %v", err, inner.cleanUpErr)
	}
	timed, ok := p.(challenge.ProviderTimeout)
	if !ok {
		t.Fatal("the provider's timeout was lost")
	}
	timeout, interval := timed.Timeout()
	if timeout != time.Hour || interval != time.Minute {
		t.Errorf("the provider's timeout became %v and %v", timeout, interval)
	}
	if _, ok := p.(interface{ Sequential() time.Duration }); ok {
		t.Error("a provider that is not sequential became one")
	}
}
