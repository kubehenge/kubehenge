package appliance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	healthPoll    = 2 * time.Second
	healthRequest = 5 * time.Second
	settleTick    = time.Second
)

type ServiceCheck struct {
	CertFile   string
	StoredFile string
	Address    string
	Wait       time.Duration
	Settle     time.Duration
	Restarts   func(ctx context.Context) (int, error)
	Report     func(HealthEvent)
	Now        func() time.Time
	After      func(d time.Duration) <-chan time.Time
}

type HealthStage int

const (
	StageConnecting HealthStage = iota
	StageCertificate
	StageAnswered
	StageSettling
	StageStayedUp
)

type HealthEvent struct {
	Stage   HealthStage
	Address string
	File    string
	Total   time.Duration
	Left    time.Duration
	Elapsed time.Duration
}

type CertificateError struct {
	Address, File string
	Expected      *x509.Certificate
	Presented     *x509.Certificate
}

func (e *CertificateError) Error() string {
	return fmt.Sprintf("%s serves a certificate other than %s: expected %s, presented %s",
		e.Address, e.File, describeCertificate(e.Expected), describeCertificate(e.Presented))
}

func describeCertificate(c *x509.Certificate) string {
	if c == nil {
		return "none"
	}
	name := c.Subject.CommonName
	switch {
	case name != "":
	case len(c.DNSNames) > 0:
		name = c.DNSNames[0]
	case len(c.IPAddresses) > 0:
		name = c.IPAddresses[0].String()
	default:
		name = "an unnamed certificate"
	}
	issuer := c.Issuer.CommonName
	if issuer == "" {
		issuer = c.Issuer.String()
	}
	sum := sha256.Sum256(c.Raw)
	return fmt.Sprintf("%s (issued by %s, sha256 %s)", name, issuer, hex.EncodeToString(sum[:8]))
}

func (c *ServiceCheck) Healthy(ctx context.Context) error {
	began := c.now()
	err := c.untilAnswers(ctx, began)
	if err != nil {
		return err
	}
	restarts := c.Restarts
	if restarts == nil {
		restarts = serviceRestarts
	}
	before, err := restarts(ctx)
	if err != nil {
		return err
	}
	return c.stayUp(ctx, restarts, before)
}

func (c *ServiceCheck) Client() (*http.Client, string, error) {
	p, err := c.pinnedClient()
	if err != nil {
		return nil, "", err
	}
	return p.client, p.base, nil
}

type expectedClient struct {
	client *http.Client
	base   string
	leaf   *x509.Certificate
	file   string
}

func (c *ServiceCheck) pinnedClient() (expectedClient, error) {
	_, port, err := net.SplitHostPort(c.Address)
	if err != nil {
		return expectedClient{}, fmt.Errorf("the interface's address: %w", err)
	}
	leaf, file, err := c.expected()
	if err != nil {
		return expectedClient{}, err
	}
	var name string
	switch {
	case len(leaf.DNSNames) > 0:
		name = leaf.DNSNames[0]
	case len(leaf.IPAddresses) > 0:
		name = leaf.IPAddresses[0].String()
	default:
		return expectedClient{}, errors.New("the interface's certificate names no host")
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	pinned := &tls.Config{
		ServerName: name, MinVersion: tls.VersionTLS12, RootCAs: roots,
		// Verified as of the first valid moment: against the clock an expired certificate would fail and roll back every upgrade.
		Time: func() time.Time { return leaf.NotBefore },
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !bytes.Equal(cs.PeerCertificates[0].Raw, leaf.Raw) {
				var presented *x509.Certificate
				if len(cs.PeerCertificates) > 0 {
					presented = cs.PeerCertificates[0]
				}
				return &CertificateError{Address: c.Address, File: file, Expected: leaf, Presented: presented}
			}
			return nil
		},
	}
	dialer := &net.Dialer{Timeout: healthRequest}
	transport := &http.Transport{
		TLSClientConfig: pinned,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, c.Address)
		},
	}
	return expectedClient{
		client: &http.Client{Transport: transport, Timeout: healthRequest}, base: "https://" + net.JoinHostPort(name, port), leaf: leaf, file: file,
	}, nil
}

func (c *ServiceCheck) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *ServiceCheck) after(d time.Duration) <-chan time.Time {
	if c.After != nil {
		return c.After(d)
	}
	return time.After(d)
}

func (c *ServiceCheck) report(e HealthEvent) {
	if c.Report != nil {
		e.Address = c.Address
		c.Report(e)
	}
}

func (c *ServiceCheck) stayUp(ctx context.Context, restarts func(context.Context) (int, error), before int) error {
	start := c.now()
	c.report(HealthEvent{Stage: StageSettling, Total: c.Settle, Left: c.Settle})
	for {
		left := c.Settle - c.now().Sub(start)
		if left <= 0 {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the interface to settle: %w", ctx.Err())
		case <-c.after(min(settleTick, left)):
		}
		elapsed := c.now().Sub(start).Round(time.Second)
		after, err := restarts(ctx)
		if err != nil {
			return err
		}
		if after != before {
			return fmt.Errorf("the interface stopped and was restarted %d times, %s into the %s it had to stay up", after-before, elapsed, c.Settle)
		}
		if _, err = c.probe(ctx); err != nil {
			return fmt.Errorf("the interface stopped answering %s into the %s it had to stay up: %w", elapsed, c.Settle, err)
		}
		c.report(HealthEvent{Stage: StageSettling, Total: c.Settle, Left: max(c.Settle-c.now().Sub(start), 0)})
	}
	c.report(HealthEvent{Stage: StageStayedUp, Total: c.Settle})
	return nil
}

func (c *ServiceCheck) expected() (*x509.Certificate, string, error) {
	return ServedCertificate(c.CertFile, c.StoredFile, time.Now())
}

func (c *ServiceCheck) probe(ctx context.Context) (string, error) {
	p, err := c.pinnedClient()
	if err != nil {
		return "", err
	}
	err = answers(ctx, p.client, p.base+"/api/health")
	p.client.CloseIdleConnections()
	if verr := (*tls.CertificateVerificationError)(nil); errors.As(err, &verr) {
		var presented *x509.Certificate
		if len(verr.UnverifiedCertificates) > 0 {
			presented = verr.UnverifiedCertificates[0]
		}
		err = &CertificateError{Address: c.Address, File: p.file, Expected: p.leaf, Presented: presented}
	}
	return p.file, err
}

func (c *ServiceCheck) untilAnswers(ctx context.Context, began time.Time) error {
	deadline := began.Add(c.Wait)
	var last error
	for {
		left := max(deadline.Sub(c.now()), 0)
		c.report(HealthEvent{Stage: StageConnecting, Total: c.Wait, Left: left})
		asked, cancel := context.WithTimeout(ctx, left)
		file, err := c.probe(asked)
		cut := asked.Err() != nil
		cancel()
		if err == nil {
			c.report(HealthEvent{Stage: StageCertificate, File: file})
			c.report(HealthEvent{Stage: StageAnswered, Elapsed: c.now().Sub(began)})
			return nil
		}
		if last == nil || !cut {
			last = err
		}
		left = deadline.Sub(c.now())
		if left <= 0 {
			return fmt.Errorf("the interface at %s did not answer within %s: %w", c.Address, c.Wait, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the interface at %s did not answer within %s: %w", c.Address, c.Wait, last)
		case <-c.after(min(healthPoll, left)):
		}
	}
}

func answers(ctx context.Context, client *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("asking the interface: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("asking the interface: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("the interface answered %s", resp.Status)
	}
	return nil
}

func serviceRestarts(ctx context.Context) (int, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "show", "--property=NRestarts", "--value", "kubehenge.service").Output()
	if err != nil {
		return 0, fmt.Errorf("systemctl show kubehenge.service: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("systemctl show kubehenge.service: %w", err)
	}
	return n, nil
}
