package assist

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// wantProofKey asks for the key of a secret, which is its hash where the store holds it.
func wantProofKey(t *testing.T, s *Store, secret string, holds bool) {
	t.Helper()
	h := sha256.Sum256([]byte(secret))
	key, err := s.ProofKey(t.Context(), sha256.Sum256(h[:]))
	if err != nil {
		t.Fatal(err)
	}
	if want := string(h[:]); holds && string(key) != want || !holds && key != nil {
		t.Errorf("%q: key %x, held %t", secret, key, holds)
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
	wantProofKey(t, s, key, true)
	wantProofKey(t, s, "access", false)
	sum := sha256.Sum256([]byte("access"))
	tokens, err := json.Marshal(map[string]string{"access": base64.RawURLEncoding.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveTokens(t.Context(), signedIn.ID, tokens); err != nil {
		t.Fatal(err)
	}
	wantProofKey(t, s, "access", true)
	next, err := s.NewKey(t.Context(), g.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantProofKey(t, s, key, false)
	wantProofKey(t, s, next, true)
	f.clock = f.clock.Add(grantLife + time.Hour)
	wantProofKey(t, s, next, false)
	wantProofKey(t, s, "access", true)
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
	wantProofKey(t, restored, key, true)
}
