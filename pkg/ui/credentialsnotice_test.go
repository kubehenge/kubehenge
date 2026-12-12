package ui

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
)

func TestManagementCredentialsEndingSoonAreWarnedOf(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name    string
		expires time.Time
		want    bool
	}{
		{"a year left", now.AddDate(1, 0, 0), false},
		{"29 days left", now.Add(29 * 24 * time.Hour), true},
		{"ended", now.Add(-time.Hour), true},
		{"not recorded", time.Time{}, false},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "management"), 0o750); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(appliance.Applied{CredentialsExpire: c.expires})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "management", "applied.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{Appliance: &appliance.Appliance{Dir: dir}, clock: func() time.Time { return now }}
		found := notifyFound{}
		s.findCredentials(&found)
		if got := len(found.problems) == 1 && found.problems[0].Key == notifyCredentialsKey && found.problems[0].Severity == notify.Warning; got != c.want {
			t.Errorf("%s: problems %+v", c.name, found.problems)
		}
	}
}

func TestEtcdBackupCredentialsAreWarnedOfOnlyOnceTheRenewalHadItsTries(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		left time.Duration
		want bool
	}{
		{"20 days left", 20 * 24 * time.Hour, false},
		{"10 days left", 10 * 24 * time.Hour, true},
	} {
		dir := t.TempDir()
		a := &appliance.Appliance{Dir: dir}
		if err := os.MkdirAll(filepath.Join(dir, "etcd-backup"), 0o750); err != nil {
			t.Fatal(err)
		}
		cfg := "context: m\ncontexts:\n  m:\n    crt: " + certificateEnding(t, now.Add(c.left)) + "\n    key: a2V5\n"
		if err := os.WriteFile(filepath.Join(dir, "etcd-backup", "talosconfig"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{Appliance: a, clock: func() time.Time { return now }}
		found := notifyFound{}
		s.findCredentials(&found)
		if got := len(found.problems) == 1 && found.problems[0].Key == notifyEtcdCredentialsKey; got != c.want {
			t.Errorf("%s: problems %+v", c.name, found.problems)
		}
	}
}

func certificateEnding(t *testing.T, notAfter time.Time) string {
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
