package ui

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func TestEtcdBackupCredentialsAreWarnedOfOnlyOnceTheRenewalHadItsTries(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		left map[string]time.Duration
		want bool
	}{
		{"20 days left", map[string]time.Duration{"talosconfig": 20 * 24 * time.Hour}, false},
		{"10 days left", map[string]time.Duration{"talosconfig": 10 * 24 * time.Hour}, true},
		{"10 days left for the volume alone", map[string]time.Duration{"volume-talosconfig": 10 * 24 * time.Hour}, true},
		{"10 days left for the volume, 20 for the bucket", map[string]time.Duration{
			"talosconfig": 20 * 24 * time.Hour, "volume-talosconfig": 10 * 24 * time.Hour,
		}, true},
		{"10 days left for the bucket, 20 for the volume", map[string]time.Duration{
			"talosconfig": 10 * 24 * time.Hour, "volume-talosconfig": 20 * 24 * time.Hour,
		}, true},
	} {
		dir := t.TempDir()
		a := &appliance.Appliance{Dir: dir}
		if err := os.MkdirAll(filepath.Join(dir, "etcd-backup"), 0o750); err != nil {
			t.Fatal(err)
		}
		for name, left := range c.left {
			cfg := "context: m\ncontexts:\n  m:\n    crt: " + certificateEnding(t, now.Add(left)) + "\n    key: a2V5\n"
			if err := os.WriteFile(filepath.Join(dir, "etcd-backup", name), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s := &Server{Appliance: a, clock: func() time.Time { return now }}
		found := notifyFound{}
		s.findEtcdCredentials(&found)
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
