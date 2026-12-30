package oauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"
)

var proofNonce = sha256.Sum256([]byte("nonce"))

// proofRig serves the certificate *served, behind a proxy where *proxied is set.
func proofRig(t *testing.T) (*rig, *[]byte, *bool) {
	t.Helper()
	r := newRig(t)
	sum := sha256.Sum256([]byte("certificate"))
	served, proxied := sum[:], false
	r.s.config.Fingerprint = func(*http.Request) ([]byte, bool) { return served, proxied }
	return r, &served, &proxied
}

func (r *rig) askProof(secret string) []byte {
	r.t.Helper()
	h := sha256.Sum256([]byte(secret))
	hashed := sha256.Sum256(h[:])
	body, err := json.Marshal(map[string]string{
		"nonce": base64.RawURLEncoding.EncodeToString(proofNonce[:]), "hash": base64.RawURLEncoding.EncodeToString(hashed[:]),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	w := r.do(http.MethodPost, proofPath, "application/json", string(body))
	if w.Code != http.StatusOK || w.Header().Get(cacheControl) != noStore {
		r.t.Fatalf("proof: %d %s", w.Code, w.Body)
	}
	proof, err := base64.RawURLEncoding.DecodeString(text(decode(r.t, w), "proof"))
	if err != nil || len(proof) != sha256.Size {
		r.t.Fatalf("proof %s: %v", w.Body, err)
	}
	return proof
}

func proven(secret string, certificate []byte) []byte {
	h := sha256.Sum256([]byte(secret))
	mac := hmac.New(sha256.New, h[:])
	_, _ = mac.Write(append(proofNonce[:], certificate...))
	return mac.Sum(nil)
}

func TestAnExpiredAccessTokenProvesTheCertificateNowServed(t *testing.T) {
	t.Parallel()
	r, served, proxied := proofRig(t)
	_, tokens := r.signIn()
	access := text(tokens, "access_token")
	r.now = r.now.Add(2 * accessLifetime)
	r.wantAccess(access, ErrInvalidToken)
	if !hmac.Equal(r.askProof(access), proven(access, *served)) {
		t.Error("wrong proof")
	}
	next := sha256.Sum256([]byte("renewed"))
	*served, *proxied = next[:], true
	if !hmac.Equal(r.askProof(access), proven(access, next[:])) {
		t.Error("the proof is not of the certificate now served")
	}
}

func TestAnUnknownHashLooksLikeAKnownOne(t *testing.T) {
	t.Parallel()
	r, served, _ := proofRig(t)
	for range 3 * maxPerAddress {
		first, second := r.askProof("unknown"), r.askProof("unknown")
		if hmac.Equal(first, second) || hmac.Equal(first, proven("unknown", *served)) {
			t.Fatal("an unknown hash gets no random proof")
		}
	}
}

func TestProofWithoutAPublicAddressAndWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	r, _, _ := proofRig(t)
	r.public = ""
	r.askProof("key")
	r.wantError(r.do(http.MethodPost, proofPath, "application/json", `{"nonce":"AA","hash":"AA"}`), http.StatusBadRequest, errRequest)
	r.store.broken = errors.New("broken")
	body := `{"nonce":"` + challenge() + `","hash":"` + challenge() + `"}`
	r.wantError(r.do(http.MethodPost, proofPath, "application/json", body), http.StatusServiceUnavailable, errUnavailable)
}

func TestTheRedirectNamesTheCertificateServed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		proxied bool
		want    string
	}{
		"served":  {want: "abab"},
		"proxied": {proxied: true, want: proxiedPrint},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.s.config.Fingerprint = func(*http.Request) ([]byte, bool) { return []byte{0xab, 0xab}, c.proxied }
			client := r.register(callback)
			id := r.requestID(client, callback)
			r.now = r.now.Add(time.Minute)
			if _, err := r.s.Pending(id, "me@pve"); err != nil {
				t.Fatal(err)
			}
			to, err := r.s.Finish(t.Context(), id, "me@pve", true, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := location(t, to).Get(paramFingerprint); got != c.want {
				t.Errorf("fingerprint %q, want %q", got, c.want)
			}
		})
	}
}
