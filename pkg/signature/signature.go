// Package signature signs and verifies the files Kubehenge publishes, with Ed25519.
package signature

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
)

func Sign(data []byte, key ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, data))
}

func Verify(data []byte, signatures string, keys []ed25519.PublicKey) bool {
	for line := range strings.Lines(signatures) {
		sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
		if err != nil || len(sig) != ed25519.SignatureSize {
			continue
		}
		for _, k := range keys {
			if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, data, sig) {
				return true
			}
		}
	}
	return false
}

func PrivateKey(file []byte) (ed25519.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(string(file))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the private key file holds no Ed25519 seed")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
