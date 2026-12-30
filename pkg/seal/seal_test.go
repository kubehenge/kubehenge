package seal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"testing"
)

func TestSeal(t *testing.T) {
	t.Parallel()
	key, use, plain := bytes.Repeat([]byte{1}, KeySize), []byte("a use"), []byte("secret")
	sealed, err := Seal(key, plain, use)
	if err != nil {
		t.Fatal(err)
	}
	// What the appliance keeps on disk: the nonce, then the sealed text.
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	got, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], use)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatal("another format", err)
	}
	if got, err = Open(key, sealed, use); err != nil || !bytes.Equal(got, plain) {
		t.Fatal("it does not open", err)
	}
	for name, open := range map[string]func() ([]byte, error){
		"another use": func() ([]byte, error) { return Open(key, sealed, []byte("another")) },
		"another key": func() ([]byte, error) { return Open(make([]byte, KeySize), sealed, use) },
		"short key":   func() ([]byte, error) { return Open(key[:16], sealed, use) },
		"cut":         func() ([]byte, error) { return Open(key, sealed[:5], use) },
	} {
		if _, err := open(); err == nil {
			t.Error("opens with", name)
		}
	}
}
