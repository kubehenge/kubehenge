package appliance

import (
	"bytes"
	"encoding/base64"
	"os"
	"testing"

	"filippo.io/age"
)

func TestApplianceOpensX25519Keys(t *testing.T) {
	t.Parallel()
	x, err := age.GenerateX25519Identity() //nolint:staticcheck // the keys 0.6 made are the ones under test
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealIdentity(x, passphrase, 0)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := openIdentity(bytes.NewReader(sealed), passphrase)
	if err != nil || opened.String() != x.String() {
		t.Fatalf("the management snapshot key did not open: %v", err)
	}

	a, _ := newAppliance(t)
	if err = os.MkdirAll(a.etcdBackupDir(), privateDir); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(a.specKeyFile(), []byte(x.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w, err := age.Encrypt(&out, x.Recipient())
	if err == nil {
		_, err = w.Write([]byte("secret"))
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.OpenSpecSecret(base64.StdEncoding.EncodeToString(out.Bytes()))
	if err != nil || string(got) != "secret" {
		t.Fatalf("the spec key did not open a sealed Secret: %q, %v", got, err)
	}
}
