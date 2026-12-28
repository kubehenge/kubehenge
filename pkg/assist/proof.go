package assist

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

// proofIndex finds a secret's hash by the hash of that hash. It is built again after a change,
// which replaces the contents, and after grants expire, which shortens them.
type proofIndex struct {
	of     *contents
	grants int
	keys   map[[sha256.Size]byte][]byte
}

// ProofKey returns the SHA-256 of the key or access token whose own SHA-256 is hashed, or nil. A
// stopped grant and an expired access token count, since this opens nothing.
func (s *Store) ProofKey(ctx context.Context, hashed [sha256.Size]byte) ([]byte, error) {
	var key []byte
	err := s.read(ctx, func(c *contents) {
		if s.proofs.of != c || s.proofs.grants != len(c.Grants) {
			s.proofs = indexProofs(c)
		}
		key = s.proofs.keys[hashed]
	})
	return key, err
}

func indexProofs(c *contents) proofIndex {
	keys := map[[sha256.Size]byte][]byte{}
	add := func(h []byte) {
		if len(h) == sha256.Size {
			keys[sha256.Sum256(h)] = h
		}
	}
	for _, r := range c.Grants {
		add(r.KeyHash)
		var tokens struct {
			Access string `json:"access"`
		}
		if json.Unmarshal(r.Tokens, &tokens) == nil {
			if h, err := base64.RawURLEncoding.DecodeString(tokens.Access); err == nil {
				add(h)
			}
		}
	}
	return proofIndex{of: c, grants: len(c.Grants), keys: keys}
}
