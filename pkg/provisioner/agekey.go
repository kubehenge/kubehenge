package provisioner

import (
	"fmt"
	"strings"

	"filippo.io/age"
)

// AgeRecipient is the public half of an AgeKey.
type AgeRecipient interface {
	age.Recipient
	String() string
}

// AgeKey is a stored age secret key of either kind age makes.
type AgeKey struct {
	age.Identity

	recipient AgeRecipient
	secret    string
}

// NewAgeKey wraps a hybrid identity.
func NewAgeKey(id *age.HybridIdentity) *AgeKey {
	return &AgeKey{Identity: id, recipient: id.Recipient(), secret: id.String()}
}

// ParseAgeKey reads a secret key of either kind age makes.
func ParseAgeKey(s string) (*AgeKey, error) {
	s = strings.TrimSpace(s)
	hybrid, err := age.ParseHybridIdentity(s)
	if err == nil {
		return NewAgeKey(hybrid), nil
	}
	x, xerr := age.ParseX25519Identity(s)
	if xerr != nil {
		return nil, fmt.Errorf("parsing an age secret key: %w", err)
	}
	return &AgeKey{Identity: x, recipient: x.Recipient(), secret: x.String()}, nil
}

// Recipient is the key the secret key decrypts for.
func (k *AgeKey) Recipient() AgeRecipient { return k.recipient } //nolint:ireturn // the two kinds have different recipient types

func (k *AgeKey) String() string { return k.secret }
