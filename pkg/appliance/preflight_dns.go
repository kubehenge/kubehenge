package appliance

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	defaultDNSTimeout = 3 * time.Second
	// maxUDPReply is the largest reply read over UDP. Larger ones come truncated, and are asked again
	// over TCP.
	maxUDPReply = 4096
)

// dnsAnswer is what one DNS server said of the Proxmox VE URL's host.
type dnsAnswer struct {
	server string
	addrs  []netip.Addr
	// known is false when the server gave no usable answer to any name asked, so that it said nothing
	// of the host.
	known bool
	// problem is empty for an answer. Otherwise it says what the server did.
	problem string
}

// dnsTopic words the findings for one host the management VMs must resolve.
type dnsTopic struct {
	// label starts a sentence about the host, as in "The proxy host x".
	label string
	// effect says what fails once setup is done when the name does not resolve.
	effect string
	// useIP says what to do instead of a name.
	useIP string
}

// checkURLResolves checks that the DNS servers the management VMs use resolve the Proxmox VE URL's
// host. The appliance may know a name from its own hosts file or resolver, while Cluster API, the
// cloud controller manager and the CSI plugin resolve it with these servers only.
func (s *Settings) checkURLResolves(inv *Inventory, f *Findings) {
	u, err := url.Parse(inv.ProxmoxURL)
	if err != nil {
		return
	}
	host := u.Hostname()
	got := s.checkHostResolves(inv, f, host, dnsTopic{
		label:  "The Proxmox VE address " + host,
		effect: "Cluster API, the cloud controller manager and the CSI plugin cannot reach Proxmox VE",
		useIP:  "Use an IP address in the URL",
	})
	if len(got) > 0 && len(inv.Route.Endpoints) > 0 && !slices.ContainsFunc(got, func(a netip.Addr) bool { return slices.Contains(inv.Route.Endpoints, a) }) {
		f.Warnings = append(f.Warnings, fmt.Sprintf("The DNS servers for the management cluster resolve %s to %s, but the appliance resolves it to %s. The management cluster would reach another host than the appliance does. Make the records match, or use an IP address in the URL.", host, joinAddrs(got), joinAddrs(inv.Route.Endpoints)))
	}
}

// checkProxyResolves is the same check for the proxy's host name, which the management VMs resolve
// to reach the proxy.
func (s *Settings) checkProxyResolves(inv *Inventory, f *Findings) {
	if s.Proxy == nil || s.Proxy.URL == "" {
		return
	}
	u, err := url.Parse(s.Proxy.URL)
	if err != nil {
		return
	}
	host := u.Hostname()
	s.checkHostResolves(inv, f, host, dnsTopic{
		label:  "The proxy host " + host,
		effect: "the management cluster cannot reach the proxy, so every download through it fails",
		useIP:  "Use an IP address in the proxy address",
	})
}

// checkHostResolves asks every DNS server of the settings for host and files what it finds. It returns
// the addresses the servers gave. A name that is an IP address, or settings without servers, need no
// check.
func (s *Settings) checkHostResolves(inv *Inventory, f *Findings, host string, t dnsTopic) []netip.Addr {
	if host == "" || len(s.DNSServers) == 0 {
		return nil
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}
	answers := make([]dnsAnswer, len(s.DNSServers))
	var wg sync.WaitGroup
	for i, server := range s.DNSServers {
		wg.Go(func() { answers[i] = inv.askDNS(server, s.dnsCandidates(host)) })
	}
	wg.Wait()
	var got []netip.Addr
	var silent, denied []string
	firstDenied, lastResolved := -1, -1
	for i, a := range answers {
		got = append(got, a.addrs...)
		switch {
		case len(a.addrs) > 0:
			lastResolved = i
		case a.known:
			denied = append(denied, a.server+" "+a.problem)
			if firstDenied < 0 {
				firstDenied = i
			}
		default:
			silent = append(silent, a.server)
		}
	}
	if len(got) > 0 {
		if firstDenied >= 0 && firstDenied < lastResolved {
			f.Warnings = append(f.Warnings, fmt.Sprintf("%s resolves on some DNS servers for the management cluster but not on all (%s). A node takes the first answer as final, so servers that do not know the name must come after those that do, or be left out.", t.label, strings.Join(denied, ", ")))
		}
		return got
	}
	if len(silent) > 0 {
		// The appliance may sit on a network the servers do not answer, or behind a firewall that drops
		// its queries, while the management VMs reach them.
		known := ""
		if len(denied) > 0 {
			known = " " + strings.Join(denied, ", ") + "."
		}
		f.Warnings = append(f.Warnings, fmt.Sprintf("Could not check from the appliance whether %s resolves, since the DNS servers for the management cluster (%s) did not answer it.%s If they do not know the name, %s once setup is done. %s, or check the name from a management VM's network.", t.label, strings.Join(silent, ", "), known, t.effect, t.useIP))
		return nil
	}
	f.Errors = append(f.Errors, fmt.Sprintf("%s does not resolve on the DNS servers for the management cluster (%s). Without it, %s. %s, or add a DNS record to a server.", t.label, strings.Join(denied, ", "), t.effect, t.useIP))
	return nil
}

func joinAddrs(addrs []netip.Addr) string {
	sorted := slices.Compact(slices.SortedFunc(slices.Values(addrs), netip.Addr.Compare))
	out := make([]string, len(sorted))
	for i, a := range sorted {
		out[i] = a.String()
	}
	return strings.Join(out, ", ")
}

// dnsCandidates are the names a management VM's resolver may try for the host: the name as given and
// then with each search domain of the settings.
func (s *Settings) dnsCandidates(host string) []string {
	names := []string{host}
	for _, d := range s.SearchDomains {
		if d = strings.Trim(d, "."); d != "" {
			names = append(names, host+"."+d)
		}
	}
	return names
}

// outcome is what a server did with one query.
type outcome int

const (
	// found is an answer with addresses.
	found outcome = iota
	// absent is NXDOMAIN, or an answer without addresses.
	absent
	// failed is silence, an error or a SERVFAIL or REFUSED, which say nothing of the name.
	failed
)

// askDNS asks one server for every candidate name, which are asked at once. The first candidate with
// addresses wins. The server does not know the host only when it said so of every candidate.
func (inv *Inventory) askDNS(server string, names []string) dnsAnswer {
	results := make([]dnsAnswer, len(names))
	outcomes := make([]outcome, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { results[i], outcomes[i] = inv.askDNSName(server, name) })
	}
	wg.Wait()
	for i := range names {
		if outcomes[i] == found {
			return results[i]
		}
	}
	if slices.Contains(outcomes, failed) {
		return dnsAnswer{server: server, problem: "did not answer"}
	}
	return dnsAnswer{server: server, known: true, problem: "does not know it"}
}

// askDNSName asks for a name's A and AAAA records at once. The resolver of the appliance is left
// out, as its hosts file and search list are not the VMs'.
func (inv *Inventory) askDNSName(server, name string) (dnsAnswer, outcome) {
	var results [2]struct {
		addrs []netip.Addr
		out   outcome
	}
	var wg sync.WaitGroup
	for i, t := range [...]dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		wg.Go(func() { results[i].addrs, results[i].out = inv.queryDNS(server, name, t) })
	}
	wg.Wait()
	addrs := slices.Concat(results[0].addrs, results[1].addrs)
	switch {
	case len(addrs) > 0:
		return dnsAnswer{server: server, addrs: addrs, known: true}, found
	case results[0].out == failed || results[1].out == failed:
		return dnsAnswer{server: server}, failed
	default:
		return dnsAnswer{server: server}, absent
	}
}

// queryDNS sends one query over UDP, and over TCP when the reply is truncated.
func (inv *Inventory) queryDNS(server, name string, qtype dnsmessage.Type) ([]netip.Addr, outcome) {
	port, timeout := inv.DNSPort, inv.DNSTimeout
	if port == "" {
		port = "53"
	}
	if timeout <= 0 {
		timeout = defaultDNSTimeout
	}
	qname, err := dnsmessage.NewName(strings.TrimSuffix(name, ".") + ".")
	if err != nil {
		return nil, absent
	}
	var id [2]byte
	if _, err = rand.Read(id[:]); err != nil {
		return nil, failed
	}
	var query dnsmessage.Message
	query.ID, query.RecursionDesired = binary.BigEndian.Uint16(id[:]), true
	query.Questions = []dnsmessage.Question{{Name: qname, Type: qtype, Class: dnsmessage.ClassINET}}
	packet, err := query.Pack()
	if err != nil {
		return nil, absent
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	address := net.JoinHostPort(server, port)
	reply, ok := exchange(ctx, "udp", address, packet, &query)
	if ok && reply.Truncated {
		reply, ok = exchange(ctx, "tcp", address, packet, &query)
	}
	if !ok {
		return nil, failed
	}
	if reply.RCode == dnsmessage.RCodeNameError {
		return nil, absent
	}
	if reply.RCode != dnsmessage.RCodeSuccess {
		return nil, failed
	}
	var addrs []netip.Addr
	for i := range reply.Answers {
		if a, isA := reply.Answers[i].Body.(*dnsmessage.AResource); isA {
			addrs = append(addrs, netip.AddrFrom4(a.A))
		}
		if a, isAAAA := reply.Answers[i].Body.(*dnsmessage.AAAAResource); isAAAA {
			addrs = append(addrs, netip.AddrFrom16(a.AAAA).Unmap())
		}
	}
	if len(addrs) == 0 {
		return nil, absent
	}
	return addrs, found
}

// exchange sends a packet and reads the reply, over TCP with the two-byte length that stream
// transport adds.
// ok is false for any failure, which the check files as a server that did not answer.
func exchange(ctx context.Context, network, address string, packet []byte, query *dnsmessage.Message) (dnsmessage.Message, bool) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, address)
	if err != nil {
		return dnsmessage.Message{}, false
	}
	defer func() { _ = conn.Close() }()
	if deadline, has := ctx.Deadline(); has && conn.SetDeadline(deadline) != nil {
		return dnsmessage.Message{}, false
	}
	if network != "tcp" {
		return exchangeDatagram(conn, packet, query)
	}
	var m dnsmessage.Message
	raw := exchangeStream(conn, packet)
	if raw == nil || m.Unpack(raw) != nil || !repliesTo(&m, query) {
		return dnsmessage.Message{}, false
	}
	return m, true
}

// repliesTo tells whether a reply is to the query: the same ID and question. The question's name is
// compared without regard to case, as a server may change it.
func repliesTo(reply, query *dnsmessage.Message) bool {
	if !reply.Response || reply.ID != query.ID || len(reply.Questions) != 1 {
		return false
	}
	got, want := reply.Questions[0], query.Questions[0]
	return got.Type == want.Type && got.Class == want.Class && strings.EqualFold(got.Name.String(), want.Name.String())
}

// exchangeDatagram keeps reading until the reply to the query arrives or the deadline passes, since a
// stray datagram on the socket is not the server's answer.
func exchangeDatagram(conn net.Conn, packet []byte, query *dnsmessage.Message) (dnsmessage.Message, bool) {
	if _, err := conn.Write(packet); err != nil {
		return dnsmessage.Message{}, false
	}
	buf := make([]byte, maxUDPReply)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return dnsmessage.Message{}, false
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) == nil && repliesTo(&m, query) {
			return m, true
		}
	}
}

func exchangeStream(conn net.Conn, packet []byte) []byte {
	framed := binary.BigEndian.AppendUint16(nil, uint16(len(packet))) //nolint:gosec // a query is a few hundred bytes
	if _, err := conn.Write(append(framed, packet...)); err != nil {
		return nil
	}
	var head [2]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return nil
	}
	raw := make([]byte, binary.BigEndian.Uint16(head[:]))
	if _, err := io.ReadFull(conn, raw); err != nil {
		return nil
	}
	return raw
}
