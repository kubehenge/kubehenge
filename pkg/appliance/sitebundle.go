package appliance

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	siteCALabel  = "Site CA:"
	proxyCALabel = "Proxy certificate:"
)

const pemCertificate = "CERTIFICATE"

const siteDialTimeout = 6 * time.Second

var siteRegistries = []string{"ghcr.io", "registry.k8s.io", "quay.io", "docker.io"}

// Docker Hub answers pulls at registry-1.docker.io.
var pullHosts = map[string]string{"docker.io": "registry-1.docker.io"}

const siteCheckTimeout = 2 * siteDialTimeout

func noteSite(j *Job, s *Settings, unchecked []string, kept SiteChainError) {
	if len(kept.Lines) > 0 {
		j.Add("Kept the certificates of the last run, since the nodes would refuse these chains:")
		for _, fault := range kept.Lines {
			j.Add(fault)
		}
	}
	if len(unchecked) > 0 {
		checked := "The Site CA"
		if s.SiteCA == "" {
			checked = "The proxy certificate"
		}
		j.Add(checked + " was not checked against " + strings.Join(unchecked, ", ") + ". They did not answer.")
	}
}

type SiteChains func(ctx context.Context, s *Settings, host string) ([]*x509.Certificate, error)

func (s *Settings) siteTrust() string {
	if s.SiteCA == "" {
		return ""
	}
	if s.SiteBundle != "" {
		return s.SiteBundle
	}
	return s.SiteCA
}

func (s *Settings) siteHosts() []string {
	hosts := []string{"factory.talos.dev", "github.com"}
	add := func(address string) {
		if u, err := url.Parse(address); err == nil && u.Scheme == schemeHTTPS && u.Host != "" && !slices.Contains(hosts, u.Host) {
			hosts = append(hosts, u.Host)
		}
	}
	for _, registry := range siteRegistries {
		mirrors := s.RegistryMirrors[registry]
		if len(mirrors) == 0 {
			mirrors = []string{"https://" + cmp.Or(pullHosts[registry], registry)}
		}
		for _, m := range mirrors {
			add(m)
		}
	}
	add("https://tuf-repo-cdn.sigstore.dev")
	if m := s.ReleaseMirror; m != nil && m.CABundle == "" {
		add(m.URL)
	}
	return hosts
}

func (a *Appliance) SiteTrustFor(ca string) string {
	if saved := a.SavedSettings(); saved != nil && saved.SiteCA == ca {
		return saved.siteTrust()
	}
	return ca
}

type SiteChainError struct {
	Lines []string
	Roots []MissingRoot
}

type MissingRoot struct {
	Name string `json:"name"`
	PEM  string `json:"pem"`
}

func WithRoots(siteCA string, roots []MissingRoot) string {
	have := strings.TrimSpace(siteCA)
	parts := []string{have}
	for _, r := range roots {
		if p := strings.TrimSpace(r.PEM); !strings.Contains(have, p) && !slices.Contains(parts, p) {
			parts = append(parts, p)
		}
	}
	return strings.TrimPrefix(strings.Join(parts, "\n"), "\n") + "\n"
}

func (f SiteChainError) Error() string { return strings.Join(f.Lines, "\n") }

func (a *Appliance) ResolveSite(ctx context.Context, s *Settings) ([]string, error) {
	authorities, err := a.siteAuthorities(s)
	clearBundles(s)
	if err != nil {
		return nil, err
	}
	if len(authorities) == 0 || a.SiteChains == nil {
		return nil, nil
	}
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	public := a.publicRoots()
	if chain := proxyChain(ctx, s.Proxy); len(chain) > 0 {
		_ = judgeChains(authorities, public, []hostChain{{chain: chain}}, now)
	}
	for _, auth := range authorities {
		*auth.bundle = auth.derived()
	}
	answered, unchecked := a.readChains(ctx, s)
	err = judgeChains(authorities, public, answered, now)
	for _, auth := range authorities {
		*auth.bundle = auth.derived()
	}
	return unchecked, err
}

func proxyChain(ctx context.Context, p *Proxy) []*x509.Certificate {
	if !p.Enabled() {
		return nil
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != schemeHTTPS {
		return nil
	}
	address := u.Host
	if u.Port() == "" {
		address = net.JoinHostPort(u.Hostname(), "443")
	}
	dial, cancel := context.WithTimeout(ctx, siteDialTimeout)
	defer cancel()
	dialer := tls.Dialer{Config: &tls.Config{
		MinVersion: tls.VersionTLS12, ServerName: u.Hostname(),
		InsecureSkipVerify: true, //nolint:gosec // only the presented chain is read, and judgeChains judges it
	}}
	conn, err := dialer.DialContext(dial, "tcp", address)
	if err != nil {
		return nil
	}
	defer func() { _ = conn.Close() }()
	tlsConn, ok := conn.(*tls.Conn)
	if !ok {
		return nil
	}
	return tlsConn.ConnectionState().PeerCertificates
}

func TrustFor(ctx context.Context, ca string, chains SiteChains) (string, error) {
	s := &Settings{SiteCA: ca}
	auth, err := newSiteAuthority(siteCALabel, ca, "", &s.SiteBundle)
	if err != nil {
		return "", err
	}
	a := &Appliance{SiteChains: chains}
	if chains == nil {
		a.SiteChains = a.DialChain
	}
	answered, _ := a.readChains(ctx, s)
	if err = judgeChains([]*siteAuthority{auth}, a.publicRoots(), answered, time.Now()); err != nil {
		return "", err
	}
	if derived := auth.derived(); derived != "" {
		return derived, nil
	}
	return ca, nil
}

func clearBundles(s *Settings) {
	s.SiteBundle = ""
	if s.Proxy != nil {
		s.Proxy.Bundle = ""
	}
}

func (a *Appliance) resolveSiteKeeping(ctx context.Context, s *Settings) ([]string, SiteChainError, error) {
	unchecked, err := a.ResolveSite(ctx, s)
	faults, ok := errors.AsType[SiteChainError](err)
	saved := a.SavedSettings()
	if !ok || saved == nil || saved.SiteCA != s.SiteCA || proxyCAOf(saved) != proxyCAOf(s) {
		return unchecked, SiteChainError{}, err
	}
	return unchecked, faults, nil
}

func proxyCAOf(s *Settings) string {
	if !s.Proxy.Enabled() {
		return ""
	}
	return s.Proxy.CABundle
}

type SiteCheck struct {
	Errors       []string
	Warnings     []string
	MissingRoots []MissingRoot
}

func (a *Appliance) CheckSite(ctx context.Context, s *Settings) SiteCheck {
	c := *s
	if s.Proxy != nil {
		proxy := *s.Proxy
		c.Proxy = &proxy
	}
	unchecked, kept, err := a.resolveSiteKeeping(ctx, &c)
	if faults, ok := errors.AsType[SiteChainError](err); ok {
		return SiteCheck{Errors: faults.Lines, MissingRoots: faults.Roots}
	}
	if err != nil {
		return SiteCheck{Errors: []string{err.Error()}}
	}
	if c.SiteCA == "" && (!c.Proxy.Enabled() || c.Proxy.CABundle == "") && a.SiteChains != nil {
		_, unchecked = a.readChains(ctx, &c)
	}
	warnings := slices.Clone(kept.Lines)
	if len(unchecked) > 0 && a.proxyAsksForLogin(ctx, &c, unchecked[0]) {
		warnings = append(warnings, "The proxy asks for a login. Add its user name and password to the proxy address.")
		unchecked = nil
	}
	for _, host := range unchecked {
		warnings = append(warnings, reachWarning(host))
	}
	return SiteCheck{Warnings: warnings, MissingRoots: kept.Roots}
}

func (a *Appliance) proxyAsksForLogin(ctx context.Context, s *Settings, host string) bool {
	dial, cancel := context.WithTimeout(ctx, siteDialTimeout)
	defer cancel()
	_, err := a.SiteChains(dial, s, host)
	return err != nil && strings.Contains(err.Error(), "Proxy Authentication Required")
}

func reachWarning(host string) string {
	covers := "a proxy, or the proxy exceptions if the host is reachable directly"
	if slices.Contains(siteRegistries, host) || host == pullHosts["docker.io"] {
		covers = "a registry mirror for it, or " + covers
	}
	return host + " did not answer. The first apply needs it, so set " + covers + "."
}

func (a *Appliance) readChains(ctx context.Context, s *Settings) ([]hostChain, []string) {
	hosts := s.siteHosts()
	chains := make([][]*x509.Certificate, len(hosts))
	failed := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		wg.Go(func() {
			dial, cancel := context.WithTimeout(ctx, siteDialTimeout)
			defer cancel()
			chains[i], failed[i] = a.SiteChains(dial, s, host)
		})
	}
	wg.Wait()
	var answered []hostChain
	var unchecked []string
	for i, host := range hosts {
		if failed[i] != nil || len(chains[i]) == 0 {
			unchecked = append(unchecked, host)
			continue
		}
		answered = append(answered, hostChain{host: host, chain: chains[i]})
	}
	return answered, unchecked
}

type siteAuthority struct {
	label  string
	pasted string
	roots  []*x509.Certificate
	copies []*x509.Certificate
	bundle *string
}

func (a *Appliance) siteAuthorities(s *Settings) ([]*siteAuthority, error) {
	saved := a.SavedSettings()
	if saved == nil {
		saved = &Settings{}
	}
	var out []*siteAuthority
	if s.SiteCA != "" {
		kept := ""
		if saved.SiteCA == s.SiteCA {
			kept = saved.SiteBundle
		}
		auth, err := newSiteAuthority(siteCALabel, s.SiteCA, kept, &s.SiteBundle)
		if err != nil {
			return nil, err
		}
		out = append(out, auth)
	}
	if s.Proxy.Enabled() && s.Proxy.CABundle != "" {
		kept := ""
		if saved.Proxy.Enabled() && saved.Proxy.CABundle == s.Proxy.CABundle {
			kept = saved.Proxy.Bundle
		}
		auth, err := newSiteAuthority(proxyCALabel, s.Proxy.CABundle, kept, &s.Proxy.Bundle)
		if err != nil {
			return nil, err
		}
		out = append(out, auth)
	}
	return out, nil
}

func newSiteAuthority(label, pasted, kept string, bundle *string) (*siteAuthority, error) {
	roots, err := parseCertificates(pasted)
	if err != nil {
		return nil, fmt.Errorf("%s the pasted text %w", label, err)
	}
	auth := &siteAuthority{label: label, pasted: pasted, roots: roots, bundle: bundle}
	held, _ := parseCertificates(kept)
	for _, c := range held {
		anchored := c.IsCA && bytes.Equal(c.RawIssuer, c.RawSubject) && len(c.AuthorityKeyId) == 0
		if !slices.ContainsFunc(roots, c.Equal) && (slices.ContainsFunc(roots, sameKey(c)) || anchored) {
			auth.add(c)
		}
	}
	return auth, nil
}

func (s *siteAuthority) add(c *x509.Certificate) {
	if !slices.ContainsFunc(s.copies, c.Equal) {
		s.copies = append(s.copies, c)
	}
}

func (s *siteAuthority) derived() string {
	if len(s.copies) == 0 {
		return ""
	}
	slices.SortFunc(s.copies, func(x, y *x509.Certificate) int { return bytes.Compare(x.Raw, y.Raw) })
	var out strings.Builder
	out.WriteString(s.pasted)
	if !strings.HasSuffix(s.pasted, "\n") {
		out.WriteByte('\n')
	}
	for _, c := range s.copies {
		out.Write(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: c.Raw}))
	}
	return out.String()
}

func (a *Appliance) publicRoots() *x509.CertPool {
	if a.sitePublic != nil {
		return a.sitePublic
	}
	return nodeRoots()
}

func (a *Appliance) DialChain(ctx context.Context, s *Settings, host string) ([]*x509.Certificate, error) {
	transport, err := s.Proxy.Transport(s.NoProxyList(a.Endpoints()...))
	if err != nil {
		return nil, fmt.Errorf("the proxy setting: %w", err)
	}
	if !s.Proxy.Enabled() {
		transport.Proxy = http.ProxyFromEnvironment
	}
	if err = trustSiteCA(transport, s.siteTrust()); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+host+"/", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", host, err)
	}
	proxy, err := transport.Proxy(req)
	if err != nil {
		return nil, fmt.Errorf("%s: the proxy: %w", host, err)
	}
	// Go's transport gives the proxy's handshake and the host's the same TLS configuration, the proxy's first.
	verifyProxy := proxy != nil && proxy.Scheme == "https"
	proxyName := ""
	if verifyProxy {
		proxyName = proxy.Hostname()
	}
	var proxyRoots *x509.CertPool
	if transport.TLSClientConfig != nil {
		proxyRoots = transport.TLSClientConfig.RootCAs
	}
	var mu sync.Mutex
	var presented []*x509.Certificate
	transport.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // VerifyConnection verifies the proxy, and judgeChains judges the host's chain
		VerifyConnection: func(cs tls.ConnectionState) error {
			mu.Lock()
			defer mu.Unlock()
			if verifyProxy {
				verifyProxy = false
				return verifyPeer(cs.PeerCertificates, proxyRoots, proxyName)
			}
			presented = cs.PeerCertificates
			return nil
		},
	}
	defer transport.CloseIdleConnections()
	resp, err := transport.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(presented) > 0 {
		return presented, nil
	}
	if err == nil {
		err = errors.New("no certificate presented")
	}
	return nil, fmt.Errorf("%s: %w", host, err)
}

func verifyPeer(peer []*x509.Certificate, roots *x509.CertPool, name string) error {
	if len(peer) == 0 {
		return errors.New("the proxy presented no certificate")
	}
	intermediates := x509.NewCertPool()
	for _, c := range peer[1:] {
		intermediates.AddCert(c)
	}
	_, err := peer[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, DNSName: name})
	if err != nil {
		return fmt.Errorf("the proxy's certificate: %w", err)
	}
	return nil
}

type hostChain struct {
	host  string
	chain []*x509.Certificate
}

func judgeChains(authorities []*siteAuthority, public *x509.CertPool, chains []hostChain, now time.Time) error {
	type labelled struct{ label, fault string }
	var faults []labelled
	hosts := map[labelled][]string{}
	var roots []*x509.Certificate
	for _, hc := range chains {
		if verifyChain(hc.chain, public, now) == nil {
			continue
		}
		if fault := nodesRefusal(authorities, public, hc.chain, now); fault.text != "" {
			label := authorityOf(authorities, hc.chain).label
			key := labelled{label, fault.text}
			if _, seen := hosts[key]; !seen {
				faults = append(faults, key)
			}
			hosts[key] = append(hosts[key], hc.host)
			if fault.root != nil && label == siteCALabel && !slices.ContainsFunc(roots, fault.root.Equal) {
				roots = append(roots, fault.root)
			}
		}
	}
	if len(faults) == 0 {
		return nil
	}
	out := SiteChainError{Lines: make([]string, 0, len(faults))}
	for _, key := range faults {
		out.Lines = append(out.Lines, key.label+" "+strings.Join(hosts[key], ", ")+". "+key.fault)
	}
	out.Roots = missingRoots(roots)
	return out
}

func missingRoots(roots []*x509.Certificate) []MissingRoot {
	out := make([]MissingRoot, 0, len(roots))
	for _, r := range roots {
		name := shortName(r)
		if slices.ContainsFunc(roots, func(o *x509.Certificate) bool { return !o.Equal(r) && shortName(o) == name }) {
			name += " (" + Fingerprint(r)[:11] + ")"
		}
		out = append(out, MissingRoot{Name: name, PEM: string(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: r.Raw}))})
	}
	return out
}

func nodesRefusal(authorities []*siteAuthority, public *x509.CertPool, chain []*x509.Certificate, now time.Time) refusal {
	fault := judgeChain(authorities, chain, now)
	if fault.text != "" && (leadsToPublicRoot(chain, public, now) || fault.root != nil && isPublicRoot(fault.root, public, now)) {
		return publicRefusal(chain, public, now)
	}
	return fault
}

func leadsToPublicRoot(chain []*x509.Certificate, public *x509.CertPool, now time.Time) bool {
	intermediates := x509.NewCertPool()
	for _, c := range chain[1:] {
		intermediates.AddCert(c)
	}
	_, err := chain[0].Verify(x509.VerifyOptions{Roots: public, Intermediates: intermediates, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err == nil
}

func isPublicRoot(root *x509.Certificate, public *x509.CertPool, now time.Time) bool {
	_, err := root.Verify(x509.VerifyOptions{Roots: public, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err == nil
}

func publicRefusal(chain []*x509.Certificate, public *x509.CertPool, now time.Time) refusal {
	if invalid, ok := errors.AsType[x509.CertificateInvalidError](verifyChain(chain, public, now)); ok {
		if fault := verifyFault(invalid); fault != "" {
			return refusal{text: fault}
		}
	}
	return refusal{text: fmt.Sprintf("The nodes refuse %q. Check the chain on the device.", subjectOf(chain[0]))}
}

func authorityOf(authorities []*siteAuthority, chain []*x509.Certificate) *siteAuthority {
	for _, c := range chain {
		for _, auth := range authorities {
			for _, r := range slices.Concat(auth.roots, auth.copies) {
				if canonicalName(c.RawIssuer) == canonicalName(r.RawSubject) || (len(c.AuthorityKeyId) > 0 && bytes.Equal(c.AuthorityKeyId, r.SubjectKeyId)) {
					return auth
				}
			}
		}
	}
	return authorities[len(authorities)-1]
}

type refusal struct {
	text string
	root *x509.Certificate
}

func (s *siteAuthority) field() string {
	if s.label == proxyCALabel {
		return "the proxy's CA"
	}
	return "the Site CA"
}

func (s *siteAuthority) lackingRoot(root *x509.Certificate) refusal {
	return refusal{fmt.Sprintf("Chain ends at %q (SHA-256 %s). Add that root to %s.", subjectOf(root), Fingerprint(root), s.field()), root}
}

func (s *siteAuthority) lackingIssuer(top *x509.Certificate, anchors, presented, path []*x509.Certificate, now time.Time) refusal {
	roots, intermediates := poolOf(anchors), poolOf(presented)
	above := slices.ContainsFunc(presented, func(p *x509.Certificate) bool {
		if slices.ContainsFunc(path, p.Equal) {
			return false
		}
		_, err := p.Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
		return err == nil
	})
	if above {
		return refusal{text: fmt.Sprintf("Have the device send %q, or add it to %s.", issuerOf(top), s.field())}
	}
	return refusal{text: fmt.Sprintf("Add %q to %s.", issuerOf(top), s.field())}
}

func judgeChain(authorities []*siteAuthority, chain []*x509.Certificate, now time.Time) refusal {
	anchors := anchorsOf(authorities)
	err := verifyChain(chain, poolOf(anchors), now)
	if err == nil {
		return refusal{}
	}
	found := renamedRoots(authorities, chain)
	for _, f := range found {
		anchors = append(anchors, f.cert)
	}
	if len(found) > 0 {
		err = verifyChain(chain, poolOf(anchors), now)
	}
	if err != nil {
		if anchored := anchoredIntermediate(chain, anchors, now); anchored != nil {
			if err = verifyChain(chain, poolOf(append(slices.Clone(anchors), anchored)), now); err == nil {
				found = append(found, renamedRoot{auth: authorityOf(authorities, chain), cert: anchored})
			}
		}
	}
	if err == nil {
		for _, f := range found {
			f.auth.add(f.cert)
		}
		return refusal{}
	}
	return chainFault(chain, anchors, authorityOf(authorities, chain), err, now)
}

func anchorsOf(authorities []*siteAuthority) []*x509.Certificate {
	var out []*x509.Certificate
	for _, auth := range authorities {
		out = append(out, auth.roots...)
		out = append(out, auth.copies...)
	}
	return out
}

func poolOf(certs []*x509.Certificate) *x509.CertPool {
	pool := x509.NewCertPool()
	for _, c := range certs {
		pool.AddCert(c)
	}
	return pool
}

func verifyChain(chain []*x509.Certificate, roots *x509.CertPool, now time.Time) error {
	intermediates := x509.NewCertPool()
	for _, c := range chain[1:] {
		intermediates.AddCert(c)
	}
	_, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err //nolint:wrapcheck // chainFault reads the verifier's own error
}

type renamedRoot struct {
	auth *siteAuthority
	cert *x509.Certificate
}

// RFC 5280 and OpenSSL compare names by value and Go by bytes, so a root renamed in other bytes is added.
func renamedRoots(authorities []*siteAuthority, chain []*x509.Certificate) []renamedRoot {
	var out []renamedRoot
	for _, c := range chain {
		for _, auth := range authorities {
			for _, r := range auth.roots {
				if bytes.Equal(c.RawIssuer, r.RawSubject) || canonicalName(c.RawIssuer) != canonicalName(r.RawSubject) || c.CheckSignatureFrom(r) != nil {
					continue
				}
				if renamed, err := withSubject(r, c.RawIssuer); err == nil {
					out = append(out, renamedRoot{auth: auth, cert: renamed})
				}
			}
		}
	}
	return out
}

func chainFault(chain, anchors []*x509.Certificate, auth *siteAuthority, verifyErr error, now time.Time) refusal {
	cur, path := chain[0], []*x509.Certificate{chain[0]}
	for {
		if fault := lapse(cur, now); fault != "" {
			return refusal{text: fault}
		}
		if slices.ContainsFunc(anchors, cur.Equal) {
			break
		}
		parent, fault := issuerIn(cur, anchors, chain[1:], path, auth, now)
		if fault.text != "" {
			return fault
		}
		if fault := presentedFault(cur, parent, anchors, auth); fault.text != "" {
			return fault
		}
		path = append(path, parent)
		cur = parent
	}
	if invalid, ok := errors.AsType[x509.CertificateInvalidError](verifyErr); ok {
		if fault := verifyFault(invalid); fault != "" {
			return refusal{text: fault}
		}
	}
	return refusal{text: fmt.Sprintf("The nodes refuse %q. Check the chain on the device.", subjectOf(chain[0]))}
}

func verifyFault(invalid x509.CertificateInvalidError) string {
	reason, c := invalid.Reason, invalid.Cert
	if reason == x509.TooManyIntermediates {
		return fmt.Sprintf("%q allows fewer intermediates than presented. Shorten the chain on the device.", subjectOf(c))
	}
	if reason == x509.CANotAuthorizedForThisName {
		return fmt.Sprintf("%q is outside its issuers' name constraints. Check them on the device.", subjectOf(c))
	}
	if reason == x509.NotAuthorizedToSign {
		return notCA(c)
	}
	if reason == x509.IncompatibleUsage {
		return fmt.Sprintf("%q is not for servers. Reissue it for server authentication.", subjectOf(c))
	}
	return ""
}

func presentedFault(cur, parent *x509.Certificate, anchors []*x509.Certificate, auth *siteAuthority) refusal {
	switch {
	case slices.ContainsFunc(anchors, parent.Equal):
		return refusal{}
	case canonicalName(parent.RawIssuer) == canonicalName(parent.RawSubject) && !slices.ContainsFunc(anchors, sameKey(parent)):
		return auth.lackingRoot(parent)
	case !bytes.Equal(cur.RawIssuer, parent.RawSubject):
		return refusal{text: fmt.Sprintf("%q encodes its issuer's name %q differently. Reissue it on the device.", subjectOf(cur), subjectOf(parent))}
	}
	return refusal{}
}

func issuerIn(cur *x509.Certificate, anchors, presented, path []*x509.Certificate, auth *siteAuthority, now time.Time) (*x509.Certificate, refusal) {
	if bytes.Equal(cur.RawIssuer, cur.RawSubject) {
		return nil, auth.lackingRoot(cur)
	}
	issuer := canonicalName(cur.RawIssuer)
	fault := ""
	for _, p := range slices.Concat(anchors, presented) {
		if slices.ContainsFunc(path, p.Equal) || canonicalName(p.RawSubject) != issuer {
			continue
		}
		err := cur.CheckSignatureFrom(p)
		_, insecure := errors.AsType[x509.InsecureAlgorithmError](err)
		switch {
		case err == nil:
			return p, refusal{}
		case insecure:
			return nil, refusal{text: fmt.Sprintf("%q is signed with %s. Nodes refuse that. Reissue it with SHA-256.", subjectOf(cur), cur.SignatureAlgorithm)}
		case !p.BasicConstraintsValid || !p.IsCA:
			fault = notCA(p)
		case p.KeyUsage != 0 && p.KeyUsage&x509.KeyUsageCertSign == 0:
			fault = fmt.Sprintf("%q may not sign certificates. Reissue it with the certificate signing key usage.", subjectOf(p))
		case slices.ContainsFunc(anchors, p.Equal):
			fault = fmt.Sprintf("%q is signed by a new %q. Paste the new root.", subjectOf(cur), subjectOf(p))
		}
	}
	if fault == "" {
		return nil, auth.lackingIssuer(cur, anchors, presented, path, now)
	}
	return nil, refusal{text: fault}
}

func sameKey(c *x509.Certificate) func(*x509.Certificate) bool {
	return func(o *x509.Certificate) bool {
		return bytes.Equal(o.RawSubjectPublicKeyInfo, c.RawSubjectPublicKeyInfo)
	}
}

func notCA(c *x509.Certificate) string {
	return fmt.Sprintf("%q is no CA. Reissue it as a CA on the device.", subjectOf(c))
}

func lapse(c *x509.Certificate, now time.Time) string {
	switch {
	case now.Before(c.NotBefore):
		return fmt.Sprintf("%q is valid from %s. Check the device's clock.", subjectOf(c), c.NotBefore.Format(time.DateOnly))
	case now.After(c.NotAfter):
		return fmt.Sprintf("%q expired on %s. Renew it on the device.", subjectOf(c), c.NotAfter.Format(time.DateOnly))
	}
	return ""
}

func parseCertificates(bundle string) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := []byte(bundle)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != pemCertificate {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("holds a certificate that does not parse: %w", err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errors.New("holds no PEM certificate")
	}
	return certs, nil
}

func subjectOf(c *x509.Certificate) string { return nameText(c.Subject.String(), c.RawSubject) }

func issuerOf(c *x509.Certificate) string { return nameText(c.Issuer.String(), c.RawIssuer) }

// Go's text of a name leaves out UniversalString values and prints VisibleString as raw bytes.
func nameText(goText string, raw []byte) string {
	rdns, ok := nameAttributes(raw)
	if !ok {
		return goText
	}
	seq := make(pkix.RDNSequence, 0, len(rdns))
	for _, rdn := range rdns {
		set := make(pkix.RelativeDistinguishedNameSET, 0, len(rdn))
		for _, atv := range rdn {
			var value any = atv.Value
			v := atv.Value
			if text, canon, ok := nameString(v); canon && ok {
				value = text
			} else if v.Class == asn1.ClassUniversal && !v.IsCompound && (v.Tag == tagVisibleString || v.Tag == asn1.TagNumericString) {
				value = string(v.Bytes)
			}
			set = append(set, pkix.AttributeTypeAndValue{Type: atv.Type, Value: value})
		}
		seq = append(seq, set)
	}
	return seq.String()
}

type nameAttribute struct {
	Type  asn1.ObjectIdentifier
	Value asn1.RawValue
}

// Go's asn1 package reads a slice type whose name ends in SET as a SET OF.
type nameAttributesSET []nameAttribute

func nameAttributes(raw []byte) ([]nameAttributesSET, bool) {
	var rdns []nameAttributesSET
	rest, err := asn1.Unmarshal(raw, &rdns)
	return rdns, err == nil && len(rest) == 0
}

// OpenSSL compares names after x509_name_canon and asn1_string_canon (crypto/x509/x_name.c), Go the encoded bytes.
func canonicalName(raw []byte) string {
	unloadable := "!" + hex.EncodeToString(raw)
	rdns, ok := nameAttributes(raw)
	if !ok {
		return unloadable
	}
	var sb strings.Builder
	for _, rdn := range rdns {
		parts := make([]string, 0, len(rdn))
		for _, atv := range rdn {
			text, canon, ok := nameString(atv.Value)
			switch {
			case !ok:
				return unloadable
			case canon:
				parts = append(parts, atv.Type.String()+"="+strconv.Quote(canonicalValue(text)))
			default:
				parts = append(parts, atv.Type.String()+"=#"+hex.EncodeToString(atv.Value.FullBytes))
			}
		}
		slices.Sort(parts)
		sb.WriteString(strings.Join(parts, "+"))
		sb.WriteByte(';')
	}
	return sb.String()
}

// The ASN.1 string types Go's asn1 package has no constant for.
const (
	tagVisibleString   = 26
	tagUniversalString = 28
)

const (
	bmpWidth       = 2
	universalWidth = 4
)

// As ASN1_STRING_to_UTF8: one-byte types as Latin-1, BMPString as UCS-2, UniversalString as UCS-4, big-endian.
// OpenSSL's name entries cannot hold VisibleString.
func nameString(v asn1.RawValue) (string, bool, bool) {
	if v.Class != asn1.ClassUniversal || v.IsCompound {
		return "", false, true
	}
	switch v.Tag {
	case asn1.TagUTF8String:
		return string(v.Bytes), true, utf8.Valid(v.Bytes)
	case asn1.TagPrintableString, asn1.TagT61String, asn1.TagIA5String:
		runes := make([]rune, len(v.Bytes))
		for i, b := range v.Bytes {
			runes[i] = rune(b)
		}
		return string(runes), true, true
	case asn1.TagBMPString:
		text, ok := ucs(v.Bytes, bmpWidth)
		return text, true, ok
	case tagUniversalString:
		text, ok := ucs(v.Bytes, universalWidth)
		return text, true, ok
	case tagVisibleString:
		return "", true, false
	}
	return "", false, true
}

// Refuses surrogates and values past Unicode as OpenSSL's UTF8_putc does.
func ucs(b []byte, width int) (string, bool) {
	if len(b)%width != 0 {
		return "", false
	}
	var out strings.Builder
	for i := 0; i < len(b); i += width {
		var r uint32
		if width == bmpWidth {
			r = uint32(binary.BigEndian.Uint16(b[i:]))
		} else {
			r = binary.BigEndian.Uint32(b[i:])
		}
		if r > unicode.MaxRune || (0xD800 <= r && r <= 0xDFFF) {
			return "", false
		}
		out.WriteRune(rune(r))
	}
	return out.String(), true
}

// As OpenSSL's asn1_string_canon: ASCII letters fold to lower case and white space runs to one space.
// Other characters stay.
func canonicalValue(s string) string {
	var out strings.Builder
	space := false
	for i := range len(s) {
		c := s[i]
		if c == ' ' || ('\t' <= c && c <= '\r') {
			space = out.Len() > 0
			continue
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		out.WriteByte(c)
	}
	return out.String()
}

// The signature no longer covers the certificate, which Go never checks for a root it is given.
func withSubject(c *x509.Certificate, name []byte) (*x509.Certificate, error) {
	return reissued(c, func(fields []asn1.RawValue, subject int) error {
		fields[subject] = asn1.RawValue{FullBytes: name}
		return nil
	})
}

// RFC 5280 and OpenSSL compare names by value and Go by bytes, so the intermediate is anchored under the name below it.
func anchoredIntermediate(chain, anchors []*x509.Certificate, now time.Time) *x509.Certificate {
	cur, path := chain[0], []*x509.Certificate{chain[0]}
	for {
		i := slices.IndexFunc(chain[1:], func(p *x509.Certificate) bool {
			return !slices.ContainsFunc(path, p.Equal) && canonicalName(p.RawSubject) == canonicalName(cur.RawIssuer) && cur.CheckSignatureFrom(p) == nil
		})
		if i < 0 {
			return nil
		}
		parent := chain[1+i]
		if slices.ContainsFunc(anchors, parent.Equal) || canonicalName(parent.RawIssuer) == canonicalName(parent.RawSubject) {
			return nil
		}
		if !bytes.Equal(cur.RawIssuer, parent.RawSubject) {
			return anchorCopy(parent, cur.RawIssuer, chain, anchors, len(path)-1, now)
		}
		cur, path = parent, append(path, parent)
	}
}

// The copy names itself as its issuer and has no authority key ID, so OpenSSL takes it as a root as Go does.
func anchorCopy(p *x509.Certificate, name []byte, chain, anchors []*x509.Certificate, below int, now time.Time) *x509.Certificate {
	chains, err := p.Verify(x509.VerifyOptions{Roots: poolOf(anchors), Intermediates: poolOf(chain[1:]), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	if err != nil {
		return nil
	}
	notAfter := p.NotAfter
	for i, c := range chains[0][1:] {
		limited := c.MaxPathLen > 0 || (c.MaxPathLen == 0 && c.MaxPathLenZero)
		if constrainsNames(c) || (limited && below+1+i > c.MaxPathLen) {
			return nil
		}
		if c.NotAfter.Before(notAfter) {
			notAfter = c.NotAfter
		}
	}
	anchor, err := reissued(p, func(fields []asn1.RawValue, subject int) error {
		fields[subject-2], fields[subject] = asn1.RawValue{FullBytes: name}, asn1.RawValue{FullBytes: name}
		if notAfter.Before(p.NotAfter) {
			validity, clampErr := endingAt(fields[subject-1], notAfter)
			if clampErr != nil {
				return clampErr
			}
			fields[subject-1] = validity
		}
		return withoutAuthorityKeyID(fields)
	})
	if err != nil {
		return nil
	}
	return anchor
}

func endingAt(validity asn1.RawValue, notAfter time.Time) (asn1.RawValue, error) {
	var times struct{ NotBefore, NotAfter asn1.RawValue }
	if _, err := asn1.Unmarshal(validity.FullBytes, &times); err != nil {
		return asn1.RawValue{}, err //nolint:wrapcheck // reissued names the fault
	}
	end, err := asn1.Marshal(notAfter.UTC())
	if err != nil {
		return asn1.RawValue{}, err //nolint:wrapcheck // reissued names the fault
	}
	der, err := derSequence(slices.Concat(times.NotBefore.FullBytes, end))
	if err != nil {
		return asn1.RawValue{}, err
	}
	return asn1.RawValue{FullBytes: der}, nil
}

func constrainsNames(c *x509.Certificate) bool {
	return len(c.PermittedDNSDomains)+len(c.ExcludedDNSDomains)+len(c.PermittedIPRanges)+len(c.ExcludedIPRanges)+
		len(c.PermittedEmailAddresses)+len(c.ExcludedEmailAddresses)+len(c.PermittedURIDomains)+len(c.ExcludedURIDomains) > 0
}

var oidAuthorityKeyID = asn1.ObjectIdentifier{2, 5, 29, 35}

const tagExtensions = 3

func withoutAuthorityKeyID(fields []asn1.RawValue) error {
	for i, f := range fields {
		if f.Class != asn1.ClassContextSpecific || f.Tag != tagExtensions {
			continue
		}
		var extensions []asn1.RawValue
		if _, err := asn1.Unmarshal(f.Bytes, &extensions); err != nil {
			return err //nolint:wrapcheck // reissued names the fault
		}
		var kept []byte
		for _, e := range extensions {
			var ext pkix.Extension
			if _, err := asn1.Unmarshal(e.FullBytes, &ext); err != nil {
				return err //nolint:wrapcheck // reissued names the fault
			}
			if !ext.Id.Equal(oidAuthorityKeyID) {
				kept = append(kept, e.FullBytes...)
			}
		}
		body, err := derSequence(kept)
		if err != nil {
			return err
		}
		wrapped, err := asn1.Marshal(asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: tagExtensions, IsCompound: true, Bytes: body})
		if err != nil {
			return err //nolint:wrapcheck // reissued names the fault
		}
		fields[i] = asn1.RawValue{FullBytes: wrapped}
	}
	return nil
}

func derSequence(body []byte) ([]byte, error) {
	return asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: body}) //nolint:wrapcheck // reissued names the fault
}

func reissued(c *x509.Certificate, change func(fields []asn1.RawValue, subject int) error) (*x509.Certificate, error) {
	var outer struct{ TBS, Algorithm, Signature asn1.RawValue }
	if rest, err := asn1.Unmarshal(c.Raw, &outer); err != nil || len(rest) > 0 {
		return nil, errors.New("holds a certificate that does not parse")
	}
	var fields []asn1.RawValue
	for body := outer.TBS.Bytes; len(body) > 0; {
		var f asn1.RawValue
		var err error
		if body, err = asn1.Unmarshal(body, &f); err != nil {
			return nil, errors.New("holds a certificate that does not parse")
		}
		fields = append(fields, f)
	}
	// A version 3 certificate leads with its version, serial number, signature algorithm, issuer and validity.
	subject := 4
	if len(fields) > 0 && fields[0].Class == asn1.ClassContextSpecific && fields[0].Tag == 0 {
		subject = 5
	}
	if len(fields) <= subject || !bytes.Equal(fields[subject].FullBytes, c.RawSubject) || change(fields, subject) != nil {
		return nil, errors.New("holds a certificate whose name cannot be copied under another encoding")
	}
	var tbs []byte
	for _, f := range fields {
		tbs = append(tbs, f.FullBytes...)
	}
	tbsDER, err := derSequence(tbs)
	if err != nil {
		return nil, errors.New("holds a certificate whose name cannot be copied under another encoding")
	}
	der, err := derSequence(slices.Concat(tbsDER, outer.Algorithm.FullBytes, outer.Signature.FullBytes))
	if err != nil {
		return nil, errors.New("holds a certificate whose name cannot be copied under another encoding")
	}
	renamed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, errors.New("holds a certificate that does not parse")
	}
	return renamed, nil
}
