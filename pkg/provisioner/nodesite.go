package provisioner

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	registryMirrorsVariable = "registryMirrors"
	trustedCAsVariable      = "trustedCAs"
	maxRegistryMirrors      = 16
	maxMirrorEndpoints      = 4
	maxTrustedCAs           = 8
	maxNodePEMBytes         = 65536
	certificateBlock        = "CERTIFICATE"
	mirrorAPIPath           = "/v2"
)

type RegistryMirror struct {
	Registry  string   `json:"registry"`
	Endpoints []string `json:"endpoints"`
	CABundle  string   `json:"caBundle,omitempty"`
}

var registryName = regexp.MustCompile(`^(\*|[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:\d{1,5})?)$`)

func validateNodeSite(old, c *clusterv1.Cluster, now time.Time) field.ErrorList {
	variables := field.NewPath("spec", "topology", "variables")
	changed := func(name string) bool { return old == nil || variableChanged(old, c, name) }
	var errs field.ErrorList
	if changed(registryMirrorsVariable) {
		mirrors, _, err := optionalVariable[[]RegistryMirror](c, registryMirrorsVariable)
		if err != nil {
			return field.ErrorList{field.Invalid(variables.Key(registryMirrorsVariable), nil, err.Error())}
		}
		errs = append(errs, checkMirrors(mirrors, variables.Key(registryMirrorsVariable), now)...)
	}
	if changed(trustedCAsVariable) {
		cas, _, err := optionalVariable[[]string](c, trustedCAsVariable)
		if err != nil {
			return append(errs, field.Invalid(variables.Key(trustedCAsVariable), nil, err.Error()))
		}
		path := variables.Key(trustedCAsVariable)
		if len(cas) > maxTrustedCAs {
			errs = append(errs, field.TooMany(path, len(cas), maxTrustedCAs))
		}
		for i, ca := range cas {
			if caErr := checkCertificates(ca, now); caErr != nil {
				errs = append(errs, field.Invalid(path.Index(i), nil, caErr.Error()))
			}
		}
	}
	if !changed(releaseMirrorVariable) {
		return errs
	}
	release, set, err := ClusterReleaseMirror(c)
	switch {
	case err != nil:
		errs = append(errs, field.Invalid(variables.Key(releaseMirrorVariable), nil, err.Error()))
	case set && release.URL == "":
		errs = append(errs, field.Required(variables.Key(releaseMirrorVariable).Child("url"), "a release mirror needs its address"))
	default:
		if checkErr := release.Check(now); checkErr != nil {
			errs = append(errs, field.Invalid(variables.Key(releaseMirrorVariable), nil, checkErr.Error()))
		}
	}
	return errs
}

func checkMirrors(mirrors []RegistryMirror, path *field.Path, now time.Time) field.ErrorList {
	var errs field.ErrorList
	if len(mirrors) > maxRegistryMirrors {
		errs = append(errs, field.TooMany(path, len(mirrors), maxRegistryMirrors))
	}
	registries := map[string]bool{}
	authorities := map[string]string{}
	for i, m := range mirrors {
		at := path.Index(i)
		switch {
		case !registryName.MatchString(m.Registry):
			errs = append(errs, field.Invalid(at.Child("registry"), m.Registry, "is no lowercase host name with an optional port, and no *"))
		case registries[m.Registry]:
			errs = append(errs, field.Duplicate(at.Child("registry"), m.Registry))
		}
		registries[m.Registry] = true
		errs = append(errs, checkEndpoints(m, at, authorities)...)
		if m.CABundle != "" {
			if err := checkCertificates(m.CABundle, now); err != nil {
				errs = append(errs, field.Invalid(at.Child("caBundle"), nil, err.Error()))
			}
		}
	}
	return errs
}

func checkEndpoints(m RegistryMirror, at *field.Path, authorities map[string]string) field.ErrorList {
	var errs field.ErrorList
	if len(m.Endpoints) == 0 || len(m.Endpoints) > maxMirrorEndpoints {
		errs = append(errs, field.Invalid(at.Child("endpoints"), len(m.Endpoints), fmt.Sprintf("takes 1 to %d addresses", maxMirrorEndpoints)))
	}
	secure := false
	seen := map[string]bool{}
	for j, endpoint := range m.Endpoints {
		ep := at.Child("endpoints").Index(j)
		u, err := mirrorAddress(endpoint)
		if err != nil {
			errs = append(errs, field.Invalid(ep, endpoint, err.Error()))
			continue
		}
		if seen[endpoint] {
			errs = append(errs, field.Duplicate(ep, endpoint))
		}
		seen[endpoint] = true
		secure = secure || u.Scheme == schemeHTTPS
		if prior, ok := authorities[u.Host]; ok && prior != strings.TrimSpace(m.CABundle) {
			errs = append(errs, field.Invalid(ep, endpoint, "its host has another authority under another registry. A node trusts one authority per mirror host"))
		}
		authorities[u.Host] = strings.TrimSpace(m.CABundle)
	}
	if m.CABundle != "" && !secure && len(m.Endpoints) > 0 {
		errs = append(errs, field.Invalid(at.Child("caBundle"), nil, "is for https:// endpoints, and none of these is"))
	}
	return errs
}

func mirrorAddress(endpoint string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	switch {
	case err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) || u.Host == "":
		return nil, errors.New("is no http:// or https:// address")
	case u.User != nil:
		return nil, errors.New("holds credentials. Give the address alone")
	case u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(endpoint, " \t\r\n'\"`$\\"):
		return nil, errors.New("has a query, a fragment or characters other than letters, digits and . _ - : /")
	case u.Path != "" && !strings.HasSuffix(u.Path, mirrorAPIPath):
		return nil, fmt.Errorf("has a path that does not end in %s", mirrorAPIPath)
	case !proxyHost.MatchString(u.Host):
		return nil, errors.New("has a host that is not a name, an IPv4 address or an IPv6 address in brackets, with an optional port")
	}
	return u, nil
}

func checkCertificates(bundle string, now time.Time) error {
	_, err := certificatesWithin(bundle, maxNodePEMBytes, now)
	return err
}

func PlainAuthorityBundle(bundle string, maxBytes int) (string, error) {
	blocks, err := certificatesWithin(bundle, maxBytes, time.Time{})
	if err != nil {
		return "", err
	}
	return encodeCertificates(blocks), nil
}

func certificatesWithin(bundle string, maxBytes int, now time.Time) ([]*pem.Block, error) {
	blocks, err := certificateBlocksWithin(bundle, maxBytes)
	if err != nil {
		return nil, err
	}
	for i, block := range blocks {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("certificate %d is no valid X.509 certificate", i+1)
		}
		switch {
		case now.IsZero():
		case now.After(cert.NotAfter):
			return nil, fmt.Errorf("certificate %d (%s) expired on %s", i+1, cert.Subject.CommonName, cert.NotAfter.UTC().Format(time.DateOnly))
		case now.Before(cert.NotBefore):
			return nil, fmt.Errorf("certificate %d (%s) is valid only from %s", i+1, cert.Subject.CommonName, cert.NotBefore.UTC().Format(time.DateOnly))
		}
	}
	return blocks, nil
}

func certificateBlocks(bundle string) ([]*pem.Block, error) {
	return certificateBlocksWithin(bundle, maxNodePEMBytes)
}

func certificateBlocksWithin(bundle string, maxBytes int) ([]*pem.Block, error) {
	if len(bundle) > maxBytes {
		return nil, fmt.Errorf("at most %d KiB", maxBytes/kibibyte)
	}
	blocks, err := pemBlocks(bundle)
	if err != nil {
		return nil, err
	}
	for _, block := range blocks {
		if block.Type != certificateBlock {
			return nil, fmt.Errorf("holds a %s. Give certificates only", strings.ToLower(block.Type))
		}
	}
	if len(blocks) == 0 {
		return nil, errors.New("holds no PEM certificate")
	}
	return blocks, nil
}

func NormaliseCertificateBundle(bundle string) (string, error) {
	blocks, err := certificateBlocks(bundle)
	if err != nil {
		return "", err
	}
	return encodeCertificates(blocks), nil
}

func encodeCertificates(blocks []*pem.Block) string {
	var out strings.Builder
	for _, block := range blocks {
		out.Write(pem.EncodeToMemory(&pem.Block{Type: certificateBlock, Bytes: block.Bytes}))
	}
	return out.String()
}

var bundleMembers = map[string]string{
	trustedCAsVariable:      "",
	registryMirrorsVariable: "caBundle",
	releaseMirrorVariable:   "caBundle",
}

func plainBundles(old, c *clusterv1.Cluster) field.ErrorList {
	variables := field.NewPath("spec", "topology", "variables")
	var errs field.ErrorList
	for i := range c.Spec.Topology.Variables {
		v := &c.Spec.Topology.Variables[i]
		member, ok := bundleMembers[v.Name]
		if ok && (old == nil || variableChanged(old, c, v.Name)) {
			errs = append(errs, plainVariable(v, member, variables.Key(v.Name))...)
		}
	}
	return errs
}

func plainVariable(v *clusterv1.ClusterVariable, member string, path *field.Path) field.ErrorList {
	var value any
	if json.Unmarshal(v.Value.Raw, &value) != nil {
		return nil
	}
	var b bundleRewrite
	if items, isList := value.([]any); isList {
		for j := range items {
			items[j] = b.at(items[j], member, path.Index(j))
		}
	} else {
		value = b.at(value, member, path)
	}
	if !b.changed {
		return b.errs
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return append(b.errs, field.InternalError(path, err))
	}
	v.Value.Raw = raw
	return b.errs
}

type bundleRewrite struct {
	errs    field.ErrorList
	changed bool
}

func (b *bundleRewrite) at(value any, member string, path *field.Path) any {
	if member == "" {
		return b.plain(value, path)
	}
	if object, isObject := value.(map[string]any); isObject && object[member] != nil {
		object[member] = b.plain(object[member], path.Child(member))
	}
	return value
}

func (b *bundleRewrite) plain(bundle any, path *field.Path) any {
	s, isString := bundle.(string)
	if !isString || s == "" {
		return bundle
	}
	out, err := NormaliseCertificateBundle(s)
	if err != nil {
		b.errs = append(b.errs, field.Invalid(path, nil, err.Error()))
		return bundle
	}
	b.changed = b.changed || out != s
	return out
}

var (
	pemLabelLine = regexp.MustCompile(`\b(BEGIN|END) [A-Z][A-Z0-9 ]*[A-Z0-9](-|$)`)
	pemBodyLine  = regexp.MustCompile(`^[A-Za-z0-9+/=]{40,}$`)
)

func checkOutsidePEMBlocks(line string, n int) error {
	line = strings.TrimSpace(line)
	switch {
	case pemLabelLine.MatchString(line) || (strings.Contains(line, "--") && strings.Contains(line, certificateBlock)):
		return fmt.Errorf("has a damaged BEGIN or END line on line %d", n)
	case pemBodyLine.MatchString(line) && strings.Trim(line, line[:1]) != "":
		return fmt.Errorf("has certificate text without its BEGIN line on line %d", n)
	}
	return nil
}

type numberedLine struct {
	n    int
	text string
}

func pemLines(bundle string) []numberedLine {
	var lines []numberedLine
	for i, line := range strings.Split(bundle, "\n") {
		line = strings.TrimRight(line, "\r")
		for j := strings.Index(line[min(1, len(line)):], "-----BEGIN "); j >= 0; j = strings.Index(line[1:], "-----BEGIN ") {
			lines = append(lines, numberedLine{i + 1, line[:j+1]})
			line = line[j+1:]
		}
		lines = append(lines, numberedLine{i + 1, line})
	}
	return lines
}

func pemBlocks(bundle string) ([]*pem.Block, error) {
	lines := pemLines(bundle)
	var blocks []*pem.Block
	var open []string
	inBlock := false
	after := 0
	for i, l := range lines {
		line := l.text
		switch {
		case inBlock && strings.HasPrefix(line, "-----BEGIN "):
			return nil, fmt.Errorf("block %d is not a complete PEM block", len(blocks)+1)
		case inBlock:
			open = append(open, line)
			if !strings.HasPrefix(line, "-----END ") {
				continue
			}
			block, rest := pem.Decode([]byte(strings.Join(open, "\n") + "\n"))
			if block == nil || len(bytes.TrimSpace(rest)) > 0 {
				return nil, fmt.Errorf("block %d is not a complete PEM block", len(blocks)+1)
			}
			blocks, open, inBlock, after = append(blocks, block), nil, false, i+1
		case strings.HasPrefix(line, "-----BEGIN "):
			open, inBlock = []string{line}, true
		default:
			if err := checkOutsidePEMBlocks(line, l.n); err != nil {
				return nil, err
			}
		}
	}
	if inBlock {
		return nil, fmt.Errorf("block %d is not a complete PEM block", len(blocks)+1)
	}
	for _, l := range lines[after:] {
		if len(blocks) > 0 && strings.TrimSpace(l.text) != "" {
			return nil, fmt.Errorf("has text after its last PEM block on line %d", l.n)
		}
	}
	return blocks, nil
}
