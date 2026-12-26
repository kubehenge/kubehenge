package assist

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// proofKey asks for the key of a secret, which is its hash where the store holds it.
func proofKey(t *testing.T, s *Store, secret string) []byte {
	t.Helper()
	h := sha256.Sum256([]byte(secret))
	key, err := s.ProofKey(t.Context(), sha256.Sum256(h[:]))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func wantProofKey(t *testing.T, s *Store, secret string) {
	t.Helper()
	hash := sha256.Sum256([]byte(secret))
	if key := proofKey(t, s, secret); !bytes.Equal(key, hash[:]) {
		t.Errorf("%q: key %x, want its hash", secret, key)
	}
}

func wantNoProofKey(t *testing.T, s *Store, secret string) {
	t.Helper()
	if key := proofKey(t, s, secret); key != nil {
		t.Errorf("%q: key %x, want none", secret, key)
	}
}

func TestProofKeyCoversKeysAndAccessTokens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, key := f.add(t, s, "a@pve")
	signedIn, _, err := s.Add(t.Context(), &NewGrant{Person: "a@pve", Name: "browser", Made: ByOAuth, Client: "c", PVEToken: "u@pve!t=secret"})
	if err != nil {
		t.Fatal(err)
	}
	wantProofKey(t, s, key)
	wantNoProofKey(t, s, "access")
	sum := sha256.Sum256([]byte("access"))
	tokens, err := json.Marshal(map[string]string{"access": base64.RawURLEncoding.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveTokens(t.Context(), signedIn.ID, tokens); err != nil {
		t.Fatal(err)
	}
	wantProofKey(t, s, "access")
	next, err := s.NewKey(t.Context(), g.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantNoProofKey(t, s, key)
	wantProofKey(t, s, next)
	f.clock = f.clock.Add(grantLife + time.Hour)
	wantNoProofKey(t, s, next)
	wantProofKey(t, s, "access")
}

func TestARestoredStoreStillProves(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	_, key := f.add(t, s, "a@pve")
	backup := t.TempDir()
	if err := os.CopyFS(backup, os.DirFS(f.dir)); err != nil {
		t.Fatal(err)
	}
	f.add(t, s, "b@pve")
	f.dir = backup
	restored := f.open(t)
	wantProofKey(t, restored, key)
}
