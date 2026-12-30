package installer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type APICandidate struct {
	Rank int
	Host string
	What string
}

func certNames(c *x509.Certificate) ([]string, []string) {
	dns := make([]string, 0, len(c.DNSNames))
	var ips []string
	for _, d := range c.DNSNames {
		dns = append(dns, strings.ToLower(d))
	}
	for _, ip := range c.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok {
			ips = append(ips, a.Unmap().String())
		}
	}
	return dns, ips
}

func parseCertFile(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse certificate: %w", err)
	}
	return cert, nil
}

func (n *Node) servedCertificate() (*x509.Certificate, string, error) {
	file := pveServedPEM
	data, err := n.readFile(file)
	if err != nil {
		file = pveNodePEM
		if data, err = n.readFile(file); err != nil {
			return nil, file, err
		}
	}
	c, err := parseCertFile(data)
	return c, file, err
}

func (*Node) memberNode(f *Facts, address string) string {
	for _, m := range f.Members {
		if m.Address == address {
			return m.Node
		}
	}
	return ""
}

func (n *Node) nameNodes(ctx context.Context, f *Facts, name string) []string {
	addrs, err := n.LookupHost(ctx, name)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, a := range addrs {
		p, err := netip.ParseAddr(a)
		if err != nil || p.Is4In6() {
			continue
		}
		owner := n.memberNode(f, p.String())
		if owner == "" {
			owner = "-"
		}
		set[owner] = true
	}
	owners := make([]string, 0, len(set))
	for o := range set {
		owners = append(owners, o)
	}
	slices.Sort(owners)
	return owners
}

func (n *Node) APICandidates(ctx context.Context, f *Facts, bridge string) []APICandidate {
	cert, _, err := n.servedCertificate()
	if err != nil {
		return nil
	}
	dns, ips := certNames(cert)
	list := n.addressCandidates(f, ips, n.bridgeAddress(ctx, bridge), bridge)
	for _, name := range dns {
		if c, ok := n.nameCandidate(ctx, f, name); ok {
			list = append(list, c)
		}
	}
	slices.SortStableFunc(list, func(a, b APICandidate) int { return cmp.Compare(a.Rank, b.Rank) })
	return firstPerHost(list)
}

func (n *Node) bridgeAddress(ctx context.Context, bridge string) string {
	if p := n.bridgeAddress4(ctx, bridge); p.IsValid() {
		return p.Addr().String()
	}
	if p := n.bridgeAddress6(ctx, bridge); p.IsValid() {
		return p.Addr().String()
	}
	return ""
}

func (n *Node) addressCandidates(f *Facts, ips []string, bridgeAddr, bridge string) []APICandidate {
	var list []APICandidate
	for _, ip := range ips {
		owner := n.memberNode(f, ip)
		switch {
		case owner == "":
			continue
		case owner != f.Node:
			list = append(list, APICandidate{8, ip, "an address of node " + owner})
		case ip == bridgeAddr:
			list = append(list, APICandidate{4, ip, "this node's address on " + bridge})
		default:
			list = append(list, APICandidate{5, ip, "an address of this node"})
		}
	}
	return list
}

func (n *Node) nameCandidate(ctx context.Context, f *Facts, name string) (APICandidate, bool) {
	if strings.HasPrefix(name, "*.") {
		if i := strings.Index(f.FQDN, "."); i < 0 || f.FQDN[i+1:] != name[2:] {
			return APICandidate{}, false
		}
		name = f.FQDN
	}
	owners := n.nameNodes(ctx, f, name)
	if len(owners) == 0 || slices.Contains(owners, "-") {
		return APICandidate{}, false
	}
	switch {
	case !strings.Contains(name, "."):
		if len(owners) == 1 && owners[0] == f.Node {
			return APICandidate{6, name, "this node's name without a domain"}, true
		}
		return APICandidate{9, name, "a name without a domain"}, true
	case len(owners) > 1:
		return APICandidate{1, name, "a name of nodes " + strings.Join(owners, ", ")}, true
	case owners[0] != f.Node:
		return APICandidate{7, name, "a name of node " + owners[0]}, true
	case name == f.FQDN:
		return APICandidate{2, name, "this node's name"}, true
	default:
		return APICandidate{3, name, "a name of this node"}, true
	}
}

func firstPerHost(list []APICandidate) []APICandidate {
	seen := map[string]bool{}
	out := list[:0]
	for _, c := range list {
		if !seen[c.Host] {
			seen[c.Host] = true
			out = append(out, c)
		}
	}
	return out
}

func TiedCandidates(list []APICandidate) []APICandidate {
	var tied []APICandidate
	for _, c := range list {
		if c.Rank == list[0].Rank {
			tied = append(tied, c)
		}
	}
	return tied
}

func APIURL(host string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host + ":8006"
}

func splitAPI(raw string) (string, string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("parse: %w", err)
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return u.Hostname(), port, nil
}

type CAKind int

const (
	CAGiven CAKind = iota
	CACluster
	CASystem
	CAServed
	CAInsecure
)

type CAChoice struct {
	Kind        CAKind
	PEM         []byte
	Subject     string
	Issuer      string
	Fingerprint string
	NeedsTrust  bool
	Pinned      bool
}

func fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

func encodeCerts(certs ...*x509.Certificate) []byte {
	out := make([]byte, 0, len(certs)*certPEMSize)
	for _, c := range certs {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return out
}

func caCerts(data []byte) []byte {
	var out []byte
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if c, err := x509.ParseCertificate(block.Bytes); err == nil && c.IsCA {
			out = append(out, pem.EncodeToMemory(block)...)
		}
	}
	if len(out) == 0 {
		return data
	}
	return out
}

func poolOf(data []byte) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(data)
	return pool
}

func verifyAPI(served []*x509.Certificate, host string, pool *x509.CertPool) (*x509.Certificate, bool) {
	if len(served) == 0 {
		return nil, false
	}
	inter := x509.NewCertPool()
	for _, c := range served[1:] {
		inter.AddCert(c)
	}
	chains, err := served[0].Verify(x509.VerifyOptions{DNSName: host, Roots: pool, Intermediates: inter})
	if err != nil || len(chains) == 0 {
		return nil, false
	}
	chain := chains[0]
	return chain[len(chain)-1], true
}

func servedAuthority(served []*x509.Certificate) *x509.Certificate {
	var root, top *x509.Certificate
	for _, c := range served[1:] {
		if c.IsCA {
			top = c
		}
		if c.CheckSignatureFrom(c) == nil && bytes.Equal(c.RawIssuer, c.RawSubject) {
			root = c
		}
	}
	for _, c := range []*x509.Certificate{root, top, served[0]} {
		if c != nil {
			return c
		}
	}
	return served[0]
}

func subjectOf(c *x509.Certificate) string { return c.Subject.String() }

func (n *Node) DecideCA(ctx context.Context, cfg *Config, apiURL string) (*CAChoice, error) {
	host, port, err := splitAPI(apiURL)
	if err != nil {
		return nil, userErr("the Proxmox VE API URL "+apiURL+" does not parse", "give another with --proxmox-url")
	}
	cluster, _ := n.readFile(clusterCA)
	if cfg.Insecure {
		return &CAChoice{Kind: CAInsecure, PEM: cluster}, nil
	}
	served, dialErr := n.Dial(ctx, host, port)
	connects := dialErr == nil && len(served) > 0
	check := func(ca []byte) (*x509.Certificate, bool) { return verifyAPI(served, host, poolOf(ca)) }
	fail := func(caFile string) error {
		if connects && served[0].VerifyHostname(host) != nil {
			names := pve.NewCertificateNameError(host, served[0]).Names
			if len(names) == 0 {
				return userErr("Proxmox VE's certificate lists no reachable address, only loopback, so it is not valid for "+host,
					"Reissue it on the node with pvecm updatecerts --force, then systemctl restart pveproxy")
			}
			return userErr(fmt.Sprintf("Proxmox VE's certificate is valid for %s, not %s", strings.Join(names, ", "), host), "Pass one of those with --proxmox-url")
		}
		return apiFailure(connects, apiURL, port, caFile)
	}
	if cfg.ProxmoxCA != "" {
		return givenCA(cfg, served, check, fail)
	}
	if !connects {
		return nil, apiFailure(connects, apiURL, port, "")
	}
	if _, ok := check(cluster); ok {
		return &CAChoice{Kind: CACluster, PEM: cluster}, nil
	}
	if system, err := n.readFile(systemCA); err == nil {
		if anchor, ok := check(system); ok {
			return &CAChoice{Kind: CASystem, PEM: encodeCerts(anchor), Subject: subjectOf(anchor), Issuer: anchor.Issuer.String(), Fingerprint: fingerprint(anchor)}, nil
		}
	}
	authority := servedAuthority(served)
	if _, ok := check(encodeCerts(authority)); ok {
		return &CAChoice{
			Kind: CAServed, PEM: encodeCerts(authority), NeedsTrust: true, Pinned: !authority.IsCA,
			Subject: subjectOf(authority), Issuer: authority.Issuer.String(), Fingerprint: fingerprint(authority),
		}, nil
	}
	return nil, fail("")
}

func givenCA(cfg *Config, served []*x509.Certificate, check func([]byte) (*x509.Certificate, bool), fail func(string) error) (*CAChoice, error) {
	given, err := os.ReadFile(cfg.ProxmoxCA)
	if err != nil {
		return nil, userErr("--proxmox-ca names no readable PEM file", "Give the CA that signed the API's certificate")
	}
	anchor, ok := check(caCerts(given))
	if !ok {
		err = fail(cfg.ProxmoxCA)
		if u, isUser := errors.AsType[*UserError](err); isUser && u.Fix == "" {
			u.Fix = missingIssuer(served, given)
		}
		return nil, err
	}
	if !anchor.IsCA {
		return nil, userErr("--proxmox-ca holds this node's own certificate, not a CA", "Give the CA that signed it")
	}
	return &CAChoice{Kind: CAGiven, PEM: encodeCerts(anchor), Subject: subjectOf(anchor), Fingerprint: fingerprint(anchor)}, nil
}

func missingIssuer(served []*x509.Certificate, file []byte) string {
	if len(served) == 0 {
		return ""
	}
	top := served[len(served)-1]
	for block, rest := pem.Decode(file); block != nil; block, rest = pem.Decode(rest) {
		if c, err := x509.ParseCertificate(block.Bytes); err == nil && bytes.Equal(c.RawSubject, top.RawIssuer) {
			return ""
		}
	}
	return fmt.Sprintf("Add the certificate of %s to the file. It issued the API's certificate and the file does not hold it", top.Issuer.String())
}

func apiFailure(connects bool, apiURL, port, caFile string) error {
	switch {
	case !connects:
		return userErr("this node cannot connect to the Proxmox VE API at "+apiURL,
			fmt.Sprintf("Open port %s in the node's firewall and set LISTEN_IP in /etc/default/pveproxy, or give another URL with --proxmox-url", port))
	case caFile != "":
		return userErr(fmt.Sprintf("the Proxmox VE API at %s serves a certificate that %s did not sign", apiURL, caFile), "")
	default:
		return userErr(fmt.Sprintf("the Proxmox VE API at %s serves a certificate that this cluster's CA did not sign", apiURL),
			"Give the CA that signed it with --proxmox-ca <file>, or another URL with --proxmox-url")
	}
}

func netDial(ctx context.Context, host, port string) ([]*x509.Certificate, error) {
	dialer := &net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("dial context: %w", err)
	}
	defer func() { _ = conn.Close() }()
	return handshake(ctx, conn, host)
}
