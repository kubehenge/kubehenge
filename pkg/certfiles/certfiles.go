// Package certfiles reads a TLS certificate and private key from files in any common format.
package certfiles

import (
	"bytes"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/smallstep/pkcs7"
	"github.com/youmark/pkcs8"
	"software.sslmate.com/src/go-pkcs12"
)

const maxFileSize = 1 << 20

var ErrPassphrase = errors.New("the passphrase is missing or wrong")

type File struct {
	Name string
	Data []byte
}

type Bundle struct {
	CertPEM       []byte
	KeyPEM        []byte
	Leaf          *x509.Certificate
	Chain         []*x509.Certificate
	Dropped       []string
	Incomplete    bool
	MissingIssuer string
}

type signingKey interface {
	crypto.Signer
	Equal(other crypto.PrivateKey) bool
}

type material struct {
	certs     []*x509.Certificate
	certFiles []string
	key       signingKey
	keyFile   string
	names     []string
}

func Read(files []File, passphrase string, roots *x509.CertPool, now time.Time) (*Bundle, error) {
	var found material
	for _, f := range files {
		found.names = append(found.names, f.Name)
		if err := found.read(f, passphrase); err != nil {
			return nil, err
		}
	}
	if found.key == nil {
		verb := " holds"
		if len(found.names) > 1 {
			verb = " hold"
		}
		return nil, errors.New(strings.Join(found.names, ", ") + verb + " no private key")
	}
	leaf := found.leafIndex()
	if leaf < 0 {
		return nil, fmt.Errorf("%s holds a private key that belongs to none of the certificates in %s",
			found.keyFile, strings.Join(found.names, ", "))
	}
	if err := checkValidity(found.certs[leaf], found.certFiles[leaf], now); err != nil {
		return nil, err
	}
	chain, used, rooted := found.buildChain(leaf)
	bundle := &Bundle{Leaf: found.certs[leaf]}
	for _, i := range chain {
		bundle.Chain = append(bundle.Chain, found.certs[i])
		bundle.CertPEM = append(bundle.CertPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: found.certs[i].Raw})...)
	}
	for i, c := range found.certs {
		if !used[i] {
			bundle.Dropped = append(bundle.Dropped, c.Subject.String())
		}
	}
	if top := bundle.Chain[len(bundle.Chain)-1]; !rooted && !trusted(top, roots, now) {
		bundle.Incomplete = true
		bundle.MissingIssuer = top.Issuer.String()
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(found.key)
	if err != nil {
		return nil, fmt.Errorf("%s holds a private key that cannot be written as PKCS#8", found.keyFile)
	}
	bundle.KeyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return bundle, nil
}

func (m *material) addCert(cert *x509.Certificate, file string) {
	for _, have := range m.certs {
		if bytes.Equal(have.Raw, cert.Raw) {
			return
		}
	}
	m.certs = append(m.certs, cert)
	m.certFiles = append(m.certFiles, file)
}

func (m *material) addKey(parsed crypto.PrivateKey, file string) error {
	key, ok := parsed.(signingKey)
	if !ok {
		return fmt.Errorf("%s holds a private key of a type that cannot sign", file)
	}
	if m.key == nil {
		m.key, m.keyFile = key, file
		return nil
	}
	if !m.key.Equal(key) {
		return fmt.Errorf("%s and %s hold different private keys, but a certificate has one", m.keyFile, file)
	}
	return nil
}

func (m *material) read(f File, passphrase string) error {
	if len(f.Data) == 0 {
		return fmt.Errorf("%s is empty, not a certificate or private key", f.Name)
	}
	if len(f.Data) > maxFileSize {
		return fmt.Errorf("%s is larger than 1 MiB, too large for a certificate or key", f.Name)
	}
	if block, _ := pem.Decode(f.Data); block != nil {
		return m.readPEM(f, passphrase)
	}
	return m.readDER(f, passphrase)
}

func (m *material) readPEM(f File, passphrase string) error {
	var skipped []string
	found := false
	rest := f.Data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		ok, err := m.addBlock(f.Name, block, passphrase)
		if err != nil {
			return err
		}
		if ok {
			found = true
		} else {
			skipped = append(skipped, block.Type)
		}
	}
	if !found {
		return notUsable(f.Name, skipped)
	}
	return nil
}

func (m *material) addBlock(name string, block *pem.Block, passphrase string) (bool, error) {
	switch block.Type {
	case "CERTIFICATE":
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return false, fmt.Errorf("%s has a CERTIFICATE block that is not a valid certificate", name)
		}
		m.addCert(cert, name)
	case "PKCS7":
		certs, err := parsePKCS7(block.Bytes)
		if err != nil {
			return false, fmt.Errorf("%s has a PKCS7 block that holds no valid certificates", name)
		}
		for _, c := range certs {
			m.addCert(c, name)
		}
	case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY":
		return true, m.addPEMKey(name, block, passphrase)
	case "ENCRYPTED PRIVATE KEY":
		key, err := withPassphrases(passphrase, func(pw string) (crypto.PrivateKey, error) {
			parsed, err := pkcs8.ParsePKCS8PrivateKey(block.Bytes, []byte(pw))
			if err != nil {
				return nil, fmt.Errorf("parse: %w", err)
			}
			return parsed, nil
		})
		if err != nil {
			return false, fmt.Errorf("%s: %w", name, ErrPassphrase)
		}
		return true, m.addKey(key, name)
	default:
		return false, nil
	}
	return true, nil
}

func (m *material) addPEMKey(name string, block *pem.Block, passphrase string) error {
	if !strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED") {
		key, ok := parseKey(block.Bytes)
		if !ok {
			return fmt.Errorf("%s has a %s block that is not a valid private key", name, block.Type)
		}
		return m.addKey(key, name)
	}
	key, err := withPassphrases(passphrase, func(pw string) (crypto.PrivateKey, error) {
		// The legacy header form has no other reader. A wrong passphrase mostly shows as a key that
		// does not parse, so the parse is part of the attempt.
		der, err := x509.DecryptPEMBlock(block, []byte(pw)) //nolint:staticcheck // the OpenSSL header form has no replacement in the standard library
		if err != nil {
			return nil, fmt.Errorf("decrypt: %w", err)
		}
		parsed, ok := parseKey(der)
		if !ok {
			return nil, errors.New("not a private key")
		}
		return parsed, nil
	})
	if err != nil {
		return fmt.Errorf("%s: %w", name, ErrPassphrase)
	}
	return m.addKey(key, name)
}

func (m *material) readDER(f File, passphrase string) error {
	if certs, err := x509.ParseCertificates(f.Data); err == nil && len(certs) > 0 {
		for _, c := range certs {
			m.addCert(c, f.Name)
		}
		return nil
	}
	if key, ok := parseKey(f.Data); ok {
		return m.addKey(key, f.Name)
	}
	bag, err := withPassphrases(passphrase, func(pw string) (pfx, error) {
		key, leaf, chain, err := pkcs12.DecodeChain(f.Data, pw)
		if err != nil {
			return pfx{}, fmt.Errorf("decode: %w", err)
		}
		return pfx{key, append([]*x509.Certificate{leaf}, chain...)}, nil
	})
	switch {
	case err == nil:
		for _, c := range bag.certs {
			m.addCert(c, f.Name)
		}
		return m.addKey(bag.key, f.Name)
	case errors.Is(err, pkcs12.ErrIncorrectPassword), errors.Is(err, pkcs12.ErrDecryption):
		return fmt.Errorf("%s: %w", f.Name, ErrPassphrase)
	}
	if certs, err := parsePKCS7(f.Data); err == nil {
		for _, c := range certs {
			m.addCert(c, f.Name)
		}
		return nil
	}
	if _, err := x509.ParsePKIXPublicKey(f.Data); err == nil {
		return fmt.Errorf("%s is a public key, not a certificate or private key", f.Name)
	}
	return notUsable(f.Name, nil)
}

type pfx struct {
	key   crypto.PrivateKey
	certs []*x509.Certificate
}

func withPassphrases[T any](passphrase string, try func(string) (T, error)) (T, error) {
	got, err := try("")
	if err != nil && passphrase != "" {
		got, err = try(passphrase)
	}
	return got, err
}

func parseKey(der []byte) (crypto.PrivateKey, bool) {
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return k, true
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, true
	}
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k, true
	}
	return nil, false
}

func parsePKCS7(der []byte) ([]*x509.Certificate, error) {
	p7, err := pkcs7.Parse(der)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if len(p7.Certificates) == 0 {
		return nil, errors.New("no certificates")
	}
	return p7.Certificates, nil
}

func notUsable(name string, skipped []string) error {
	if len(skipped) > 0 {
		return fmt.Errorf("%s holds %s, not a certificate or private key", name, strings.Join(skipped, ", "))
	}
	return fmt.Errorf("%s is not a certificate or private key in a format this reads (PEM, DER, PKCS#7 or PKCS#12)", name)
}
