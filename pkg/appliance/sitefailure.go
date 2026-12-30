package appliance

import (
	"bytes"
	"cmp"
	"context"
	"crypto/x509"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const nodeLogTimeout = 10 * time.Second

const certificateLook = time.Minute

var rejectedHost = regexp.MustCompile(`https?://([A-Za-z0-9.-]+(?::\d+)?)`)

var rejectedAuthority = regexp.MustCompile(`candidate authority certificate \\?"([^"\\]+)\\?"`)

var rejectedReason = regexp.MustCompile(`x509: ([^(\\":]+)`)

const unknownAuthority = "certificate signed by unknown authority"

func (a *Appliance) explainCertificates(ctx context.Context, j *Job, env []string, s *Settings, err error) error {
	if a.TalosLogs == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), waitsTimeout)
	defer cancel()
	admin, nodes := a.stateNodes(ctx, env)
	var said []string
	for _, node := range nodes {
		lines := a.nodeLog(ctx, admin, node)
		rejected, found := rejectedCertificate(lines)
		if !found {
			continue
		}
		said = append(said, a.refusalLine(ctx, s, node, rejected))
	}
	if len(said) == 0 {
		return err
	}
	for _, line := range said {
		j.Add(line)
	}
	a.setSiteFault(said[0])
	return fmt.Errorf("%s The run failed: %w", said[0], err)
}

func (a *Appliance) stateNodes(ctx context.Context, env []string) ([]byte, []string) {
	pulled, err := a.read(ctx, env, "state", "pull")
	if err != nil {
		return nil, nil
	}
	admin := stateTalosconfig(pulled)
	nodes, err := provisioner.TalosEndpoints(admin)
	if err != nil {
		return nil, nil
	}
	return admin, nodes
}

type refusals struct {
	last map[string]string
	said map[string]bool
}

func (r *refusals) repeated(node string, lines []string) (rejection, bool) {
	found, ok := rejectedCertificate(lines)
	if !ok {
		return rejection{}, false
	}
	before := r.last[node]
	r.last[node] = found.line
	key := node + " " + found.host
	if before == "" || before == found.line || r.said[key] {
		return rejection{}, false
	}
	r.said[key] = true
	return found, true
}

func (a *Appliance) watchCertificates(ctx context.Context, j *Job, env []string, s *Settings) func() {
	if a.TalosLogs == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		seen := &refusals{last: map[string]string{}, said: map[string]bool{}}
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(cmp.Or(a.certificatePoll, certificateLook)):
			}
			admin, nodes := a.stateNodes(ctx, env)
			for _, node := range nodes {
				if rejected, again := seen.repeated(node, a.nodeLog(ctx, admin, node)); again {
					j.Add(a.refusalLine(ctx, s, node, rejected))
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (a *Appliance) nodeLog(ctx context.Context, admin []byte, node string) []string {
	ctx, cancel := context.WithTimeout(ctx, nodeLogTimeout)
	defer cancel()
	logs, err := a.TalosLogs(ctx, admin, node)
	if err != nil {
		return nil
	}
	defer func() { _ = logs.Close() }()
	lines, err := logs.Dmesg(ctx)
	if err != nil {
		return nil
	}
	return lines
}

func (a *Appliance) refusalLine(ctx context.Context, s *Settings, node string, r rejection) string {
	refused := fmt.Sprintf("Node %s refused %s's certificate", node, r.host)
	plain := fmt.Sprintf("%s: %s.", refused, r.reason)
	switch {
	case r.reason != unknownAuthority || r.authority != "" && publicName(r.authority):
		return plain
	case r.authority != "":
		return fmt.Sprintf("%s, signed by a new %q. Paste the new root.", refused, r.authority)
	}
	check := plain + " Check the Site CA."
	chain := a.liveChain(ctx, s, r.host)
	if chain == nil {
		return check
	}
	top, presented := endOf(chain)
	public, now := a.publicRoots(), a.now()
	switch {
	case !presented || verifyChain(chain, public, now) == nil || nodesTrust(s, chain, top, now):
		return check
	case isPublicRoot(top, public, now):
		return plain
	}
	return fmt.Sprintf("%s. Add its root %q (SHA-256 %s) to the Site CA.", refused, subjectOf(top), Fingerprint(top))
}

func nodesTrust(s *Settings, chain []*x509.Certificate, top *x509.Certificate, now time.Time) bool {
	var trusted []*x509.Certificate
	bundles := []string{s.SiteCA}
	if s.Proxy.Enabled() {
		bundles = append(bundles, s.Proxy.CABundle)
	}
	for _, bundle := range bundles {
		if certs, err := parseCertificates(bundle); err == nil {
			trusted = append(trusted, certs...)
		}
	}
	if len(trusted) == 0 {
		return false
	}
	return verifyChain(chain, poolOf(trusted), now) == nil || slices.ContainsFunc(trusted, func(c *x509.Certificate) bool {
		return c.Equal(top) || sameKey(top)(c)
	})
}

func (a *Appliance) liveChain(ctx context.Context, s *Settings, host string) []*x509.Certificate {
	if a.SiteChains == nil {
		return nil
	}
	dial, cancel := context.WithTimeout(ctx, siteDialTimeout)
	defer cancel()
	chain, err := a.SiteChains(dial, s, host)
	if err != nil || len(chain) == 0 {
		return nil
	}
	return chain
}

func endOf(chain []*x509.Certificate) (*x509.Certificate, bool) {
	cur, path := chain[0], []*x509.Certificate{chain[0]}
	for !bytes.Equal(cur.RawIssuer, cur.RawSubject) {
		next := slices.IndexFunc(chain, func(p *x509.Certificate) bool {
			return !slices.ContainsFunc(path, p.Equal) && canonicalName(p.RawSubject) == canonicalName(cur.RawIssuer) && cur.CheckSignatureFrom(p) == nil
		})
		if next < 0 {
			return cur, false
		}
		cur = chain[next]
		path = append(path, cur)
	}
	return cur, true
}

type rejection struct{ host, reason, authority, line string }

func rejectedCertificate(lines []string) (rejection, bool) {
	for _, line := range slices.Backward(lines) {
		if !strings.Contains(line, "x509:") {
			continue
		}
		m := rejectedHost.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		found := rejection{host: m[1], reason: unknownAuthority, line: line}
		if reason := rejectedReason.FindStringSubmatch(line); reason != nil {
			found.reason = strings.TrimSpace(reason[1])
		}
		if a := rejectedAuthority.FindStringSubmatch(line); a != nil {
			found.authority = a[1]
		}
		return found, true
	}
	return rejection{}, false
}
