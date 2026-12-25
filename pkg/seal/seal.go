// Package seal is AES-256-GCM with a random nonce in front of the sealed text.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"fmt"
)

// KeySize is the size of a key.
const KeySize = 32

// Seal encrypts plain for one use, which only Open with the same use takes back.
func Seal(key, plain, use []byte) ([]byte, error) {
	gcm, err := aead(key)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nil, nil, plain, use), nil //nolint:gosec // G407: this GCM refuses a nonce and makes a random one
}

// Open takes back what Seal made with this key and use.
func Open(key, sealed, use []byte) ([]byte, error) {
	gcm, err := aead(key)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nil, sealed, use)
	if err != nil {
		return nil, fmt.Errorf("opening: %w", err)
	}
	return plain, nil
}

func aead(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("a key has %d bytes, not %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("the key: %w", err)
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("the key: %w", err)
	}
	return gcm, nil
}
