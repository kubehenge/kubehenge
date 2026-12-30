package provisioner

import (
	"crypto/x509"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const MaxOIDCProviders = 8

const maxURLLength = 2048

var claimName = regexp.MustCompile(`^[^\],\s]*$`)

var httpsURL = regexp.MustCompile(`^https://[^/?#@]+(/[^?#]*)?$`)

func PlainHTTPS(s string) bool {
	if len(s) > maxURLLength || !httpsURL.MatchString(s) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == schemeHTTPS && u.Host != "" && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}

func (p *OIDCProvider) Validate() error {
	switch {
	case !PlainHTTPS(p.IssuerURL):
		return fmt.Errorf("issuer %q: an https:// URL without query, fragment or user", p.IssuerURL)
	case strings.TrimSpace(p.ClientID) == "":
		return fmt.Errorf("issuer %s: clientID is required", p.IssuerURL)
	case !claimName.MatchString(p.UsernameClaim), !claimName.MatchString(p.GroupsClaim):
		return fmt.Errorf("issuer %s: a claim name holds no ], comma or white space", p.IssuerURL)
	}
	// Kubernetes keeps system: for its own users and groups, such as system:masters.
	for _, prefix := range []*string{p.UsernamePrefix, p.GroupsPrefix} {
		if prefix != nil && strings.HasPrefix(*prefix, "system:") {
			return fmt.Errorf("issuer %s: no prefix may start with %q", p.IssuerURL, "system:")
		}
	}
	if p.CertificateAuthority != "" {
		if ok := x509.NewCertPool().AppendCertsFromPEM([]byte(p.CertificateAuthority)); !ok {
			return fmt.Errorf("issuer %s: certificateAuthority holds no PEM certificate", p.IssuerURL)
		}
	}
	return nil
}

func ValidOIDC(providers []OIDCProvider) error {
	if len(providers) > MaxOIDCProviders {
		return fmt.Errorf("at most %d identity providers", MaxOIDCProviders)
	}
	seen := map[string]bool{}
	for i := range providers {
		p := &providers[i]
		if err := p.Validate(); err != nil {
			return err
		}
		if seen[p.IssuerURL] {
			return fmt.Errorf("issuer %s is listed twice", p.IssuerURL)
		}
		seen[p.IssuerURL] = true
	}
	return nil
}

func validateOIDC(c *clusterv1.Cluster) field.ErrorList {
	providers, _, err := optionalVariable[[]OIDCProvider](c, "oidc")
	if err == nil {
		err = ValidOIDC(providers)
	}
	if err != nil {
		return field.ErrorList{field.Invalid(field.NewPath("spec", "topology", "variables").Key("oidc"), nil, err.Error())}
	}
	return nil
}
