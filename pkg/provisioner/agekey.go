package provisioner

import (
	"fmt"
	"strings"

	"filippo.io/age"
)

type AgeRecipient interface {
	age.Recipient
	String() string
}

type AgeKey struct {
	age.Identity

	recipient AgeRecipient
	secret    string
}

func NewAgeKey(id *age.HybridIdentity) *AgeKey {
	return &AgeKey{Identity: id, recipient: id.Recipient(), secret: id.String()}
}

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

func ParseAgeRecipient(s string) (AgeRecipient, error) { //nolint:ireturn // the two kinds have different types
	hybrid, err := age.ParseHybridRecipient(s)
	if err == nil {
		return hybrid, nil
	}
	x, xerr := age.ParseX25519Recipient(s) //nolint:staticcheck // the keys 0.6 made still seal
	if xerr != nil {
		return nil, fmt.Errorf("parsing an age public key: %w", err)
	}
	return x, nil
}

func (k *AgeKey) PostQuantum() bool {
	_, ok := k.recipient.(*age.HybridRecipient)
	return ok
}

func (k *AgeKey) Recipient() AgeRecipient { return k.recipient } //nolint:ireturn // the two kinds have different recipient types

func (k *AgeKey) String() string { return k.secret }
