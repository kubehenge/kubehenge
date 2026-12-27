package oauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
)

const (
	proofPath = "/oauth/proof"
	// The redirect's parameter, and its value behind a proxy, whose certificate the client sees.
	paramFingerprint = "fingerprint"
	proxiedPrint     = "proxied"
)

// proof shows a client that a new certificate is still this appliance's: an HMAC over the client's
// nonce and the certificate served, keyed with the hash of a key or access token the client holds.
// Someone in between gets a proof for this certificate only. An unknown hash gets a random one.
func (s *Server) proof(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(cacheControl, noStore)
	var req struct {
		Nonce string `json:"nonce"`
		Hash  string `json:"hash"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req)
	nonce, hashed := decodeSum(req.Nonce), decodeSum(req.Hash)
	if err != nil || nonce == nil || hashed == nil {
		writeError(w, http.StatusBadRequest, errRequest, "send a nonce and a hash of 32 bytes each, as base64url without padding")
		return
	}
	if !s.ready(r.Context()) {
		unavailable(w)
		return
	}
	key, err := s.config.Store.ProofKey(r.Context(), [sha256.Size]byte(hashed))
	if err != nil {
		slog.ErrorContext(r.Context(), "OAuth grant store", keyError, err)
		unavailable(w)
		return
	}
	var certificate []byte
	if s.config.Fingerprint != nil {
		certificate, _ = s.config.Fingerprint(r)
	}
	var proof []byte
	if key == nil || certificate == nil {
		proof = make([]byte, sha256.Size)
		_, _ = rand.Read(proof) // crypto/rand.Read never fails
	} else {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write(slices.Concat(nonce, certificate))
		proof = mac.Sum(nil)
	}
	writeJSON(w, http.StatusOK, map[string]string{"proof": base64.RawURLEncoding.EncodeToString(proof)})
}

func decodeSum(encoded string) []byte {
	sum, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(sum) != sha256.Size {
		return nil
	}
	return sum
}
