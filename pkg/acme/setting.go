// Package acme gets the interface's certificate from an ACME server and renews it.
package acme

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-acme/lego/v5/lego"
)

const minSecretLength = 6

const (
	ProofTLSALPN = "tls-alpn-01"
	ProofHTTP    = "http-01"
	ProofDNS     = "dns-01"
)

const (
	DirectoryLetsEncrypt        = "letsencrypt"
	DirectoryLetsEncryptStaging = "letsencrypt-staging"
)

type Setting struct {
	Generation     string            `json:"generation"`
	Directory      string            `json:"directory"`
	Email          string            `json:"email,omitempty"`
	KeyID          string            `json:"keyID,omitempty"`
	HMACKey        string            `json:"hmacKey,omitempty"`
	DirectoryCA    string            `json:"directoryCA,omitempty"`
	Proof          string            `json:"proof"`
	Profile        string            `json:"profile,omitempty"`
	DNSProvider    string            `json:"dnsProvider,omitempty"`
	DNSCredentials map[string]string `json:"dnsCredentials,omitempty"`
	Resolvers      []string          `json:"resolvers,omitempty"`
}

type Request struct {
	Directory              string            `json:"directory"`
	Email                  string            `json:"email,omitempty"`
	ExternalAccountBinding *Binding          `json:"externalAccountBinding,omitempty"`
	DirectoryCA            string            `json:"directoryCA,omitempty"`
	Proof                  string            `json:"proof"`
	Profile                string            `json:"profile,omitempty"`
	DNSProvider            string            `json:"dnsProvider,omitempty"`
	DNSCredentials         map[string]string `json:"dnsCredentials,omitempty"`
	Resolvers              []string          `json:"resolvers,omitempty"`
}

type Binding struct {
	KeyID   string `json:"keyID"`
	HMACKey string `json:"hmacKey,omitempty"`
}

type RefusalError struct {
	Code    string
	Message string
}

func (r *RefusalError) Error() string { return r.Message }

func refuse(code, message string, args ...any) *RefusalError {
	return &RefusalError{Code: code, Message: fmt.Sprintf(message, args...)}
}

const (
	CodeNoPublicName  = "acme-no-public-name"
	CodeDirectory     = "acme-directory"
	CodeProof         = "acme-proof"
	CodeBinding       = "acme-binding"
	CodeDirectoryCA   = "acme-directory-ca"
	CodeEmail         = "acme-email"
	CodeResolvers     = "acme-resolvers"
	CodeDNSProvider   = "acme-dns-provider"
	CodeDNSCredential = "acme-dns-credentials" //nolint:gosec // a refusal's code, not a credential
	CodeNoHTTP        = "acme-no-http-listener"
	CodeNotSet        = "acme-not-set"
	CodeOrdering      = "acme-ordering"
)

func directoryURL(name string) (string, *RefusalError) {
	switch name {
	case DirectoryLetsEncrypt:
		return lego.DirectoryURLLetsEncrypt, nil
	case DirectoryLetsEncryptStaging:
		return lego.DirectoryURLLetsEncryptStaging, nil
	}
	u, err := url.Parse(name)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", refuse(CodeDirectory, "The directory URL is not an https address. Give one such as https://ca.example.org/acme/directory, or %s or %s", DirectoryLetsEncrypt, DirectoryLetsEncryptStaging)
	}
	return u.String(), nil
}

func directoryPool(roots *x509.CertPool, ca string) (*x509.CertPool, error) {
	if roots == nil {
		var err error
		if roots, err = x509.SystemCertPool(); err != nil {
			roots = x509.NewCertPool()
		}
	}
	if ca == "" {
		return roots, nil
	}
	pool := roots.Clone()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		return nil, errors.New("no certificate in the directory's CA")
	}
	return pool, nil
}

func validPEM(s string) bool {
	rest := []byte(s)
	found := false
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return found
		}
		if block.Type != "CERTIFICATE" {
			return false
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return false
		}
		found = true
	}
}

func validResolver(s string) bool {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return false
	}
	_, perr := netip.ParseAddrPort(net.JoinHostPort(host, port))
	return perr == nil
}

func build(req *Request, old *Setting) (*Setting, *RefusalError) {
	dir, bad := directoryURL(strings.TrimSpace(req.Directory))
	if bad != nil {
		return nil, bad
	}
	set := &Setting{Directory: dir, Email: strings.TrimSpace(req.Email), Proof: req.Proof, Profile: strings.TrimSpace(req.Profile)}
	if set.Email != "" && !validEmail(set.Email) {
		return nil, refuse(CodeEmail, "The contact email is not an email address. Give one such as admin@example.org, or none")
	}
	if !slices.Contains([]string{ProofTLSALPN, ProofHTTP, ProofDNS}, req.Proof) {
		return nil, refuse(CodeProof, "The proof must be %s, %s or %s. Give one of these", ProofTLSALPN, ProofHTTP, ProofDNS)
	}
	if bad = bindingOf(req, old, set); bad != nil {
		return nil, bad
	}
	switch {
	case req.DirectoryCA != "":
		if !validPEM(req.DirectoryCA) {
			return nil, refuse(CodeDirectoryCA, "The directory's CA is not PEM certificates. Give the CA certificate in PEM")
		}
		set.DirectoryCA = req.DirectoryCA
	case old != nil && old.Directory == dir:
		set.DirectoryCA = old.DirectoryCA
	}
	if bad = dnsOf(req, old, set); bad != nil {
		return nil, bad
	}
	return set, nil
}

func validEmail(s string) bool {
	return !strings.ContainsAny(s, " \t,<>") && strings.Count(s, "@") == 1 && !strings.HasPrefix(s, "@") && !strings.HasSuffix(s, "@")
}

func dnsOf(req *Request, old, set *Setting) *RefusalError {
	for _, r := range req.Resolvers {
		if !validResolver(r) {
			return refuse(CodeResolvers, "The resolver %s is not an address with a port. Give one such as 192.0.2.53:53", r)
		}
	}
	set.Resolvers = slices.Clone(req.Resolvers)
	if req.Proof != ProofDNS {
		if req.DNSProvider != "" || len(req.DNSCredentials) > 0 || len(req.Resolvers) > 0 {
			return refuse(CodeDNSProvider, "A DNS provider, its credentials and resolvers belong to the %s proof only. Remove them or choose %s", ProofDNS, ProofDNS)
		}
		return nil
	}
	if req.DNSProvider == "" {
		return refuse(CodeDNSProvider, "The %s proof needs a DNS provider. Give the name of one", ProofDNS)
	}
	set.DNSProvider = req.DNSProvider
	set.DNSCredentials = map[string]string{}
	if req.DNSCredentials == nil && old != nil && old.DNSProvider == req.DNSProvider {
		set.DNSCredentials = maps.Clone(old.DNSCredentials)
	}
	for name, value := range req.DNSCredentials {
		// A pasted token often ends in a newline, which the provider's header refuses.
		value = strings.TrimSpace(value)
		if !credentialName.MatchString(name) {
			return refuse(CodeDNSCredential, "%q is not the name of a variable. Give names such as CLOUDFLARE_DNS_API_TOKEN", name)
		}
		if value == "" && old != nil && old.DNSProvider == req.DNSProvider {
			value = old.DNSCredentials[name]
		}
		set.DNSCredentials[name] = value
	}
	return nil
}

func bindingOf(req *Request, old, set *Setting) *RefusalError {
	b := req.ExternalAccountBinding
	if b == nil || (b.KeyID == "" && b.HMACKey == "") {
		return nil
	}
	set.KeyID, set.HMACKey = b.KeyID, b.HMACKey
	if set.HMACKey == "" && old != nil && old.KeyID == set.KeyID {
		set.HMACKey = old.HMACKey
	}
	if set.KeyID == "" || set.HMACKey == "" {
		return refuse(CodeBinding, "An external account binding needs a key ID and an HMAC key. Give both, or neither")
	}
	if _, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(set.HMACKey, "=")); err != nil {
		return refuse(CodeBinding, "The HMAC key is not base64url. Give the key as the ACME server showed it")
	}
	return nil
}

func (s *Setting) secrets() []string {
	var out []string
	if s.HMACKey != "" {
		out = append(out, s.HMACKey)
	}
	for _, v := range s.DNSCredentials {
		if len(v) >= minSecretLength {
			out = append(out, v)
		}
	}
	return out
}

func (s *Setting) scrub(text string) string {
	if s == nil {
		return text
	}
	for _, secret := range s.secrets() {
		for _, form := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
			text = strings.ReplaceAll(text, form, "[removed]")
		}
	}
	return text
}

func (s *Setting) marshal() ([]byte, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("encoding the setting: %w", err)
	}
	return raw, nil
}

type State struct {
	Want         string    `json:"want,omitempty"`
	Delivered    bool      `json:"delivered,omitempty"`
	Error        string    `json:"error,omitempty"`
	ErrorAt      time.Time `json:"errorAt,omitzero"`
	FailingSince time.Time `json:"failingSince,omitzero"`
	Attempts     int       `json:"attempts,omitempty"`
	NextAttempt  time.Time `json:"nextAttempt,omitzero"`
	GivenUp      bool      `json:"givenUp,omitempty"`
	LastSuccess  time.Time `json:"lastSuccess,omitzero"`
	RenewalFor   string    `json:"renewalFor,omitempty"`
	NextRenewal  time.Time `json:"nextRenewal,omitzero"`
	ARIChecked   time.Time `json:"ariChecked,omitzero"`
}

type Issued struct {
	Generation string
	OrderID    string
	CertPEM    []byte
	KeyPEM     []byte
}
