package appliance

import (
	"bytes"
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

var rejectedHost = regexp.MustCompile(`https?://([A-Za-z0-9.-]+(?::\d+)?)`)

// Go names the candidate authority it tried, also in a line that quotes the error as a JSON string.
var rejectedAuthority = regexp.MustCompile(`candidate authority certificate \\?"([^"\\]+)\\?"`)

var rejectedReason = regexp.MustCompile(`x509: ([^(\\":]+)`)

const unknownAuthority = "certificate signed by unknown authority"

func (a *Appliance) explainCertificates(ctx context.Context, j *Job, env []string, s *Settings, err error) error {
	if a.TalosLogs == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), waitsTimeout)
	defer cancel()
	pulled, readErr := a.read(ctx, env, "state", "pull")
	if readErr != nil {
		return err
	}
	admin := stateTalosconfig(pulled)
	nodes, endpointsErr := provisioner.TalosEndpoints(admin)
	if endpointsErr != nil {
		return err
	}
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

type rejection struct{ host, reason, authority string }

func rejectedCertificate(lines []string) (rejection, bool) {
	for _, line := range slices.Backward(lines) {
		if !strings.Contains(line, "x509:") {
			continue
		}
		m := rejectedHost.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		found := rejection{host: m[1], reason: unknownAuthority}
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
