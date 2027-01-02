package ui

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/acme"
	"github.com/kubehenge/kubehenge/pkg/certfiles"
	"github.com/kubehenge/kubehenge/pkg/notify"
)

var errSuperseded = errors.New("the ACME setting changed while the order ran")

func (c *InterfaceCertificate) UseACME(m *acme.Manager) {
	c.acme = m
	m.Served = func() acme.Served {
		served := c.served()
		if served == nil || served.notServed != "" {
			return acme.Served{}
		}
		return acme.Served{Leaf: served.pair.Leaf, Source: served.source, Order: served.order}
	}
	m.Deliver = c.deliverACME
}

const demoACMEFailure = "the DNS provider could not add the record _acme-challenge.kubehenge.example.org: dial udp 192.0.2.53:53: i/o timeout"

func (c *InterfaceCertificate) useDemoACME(now func() time.Time) {
	if c.acme != nil || c.demoIssue == nil {
		return
	}
	m := acme.New("")
	m.Name = func() string { return demoHost }
	m.HTTPListening = true
	m.Now = now
	m.Obtain = func(_ context.Context, set *acme.Setting, _ string, _ *x509.Certificate) ([]byte, []byte, error) {
		if set.Proof == acme.ProofDNS {
			return nil, nil, errors.New(demoACMEFailure)
		}
		return c.demoIssue(now())
	}
	m.ARI = func(context.Context, *acme.Setting, *x509.Certificate) (time.Time, error) {
		return time.Time{}, errors.New("the demo's ACME server gives no renewal information")
	}
	c.UseACME(m)
}

func (c *InterfaceCertificate) ACME() *acme.Manager { return c.acme }

func (c *InterfaceCertificate) stopACME() *acme.Snapshot {
	if c.acme == nil {
		return nil
	}
	return c.acme.Disable()
}

func (c *InterfaceCertificate) deliverACME(_ context.Context, in *acme.Issued) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.acme.Current(in.Generation) {
		return errSuperseded
	}
	now := c.acme.Now()
	b, err := certfiles.Read([]certfiles.File{{Name: "acme.pem", Data: slices.Concat(in.KeyPEM, in.CertPEM)}}, "", c.roots(), now)
	if err != nil {
		return fmt.Errorf("the certificate the ACME server gave does not read: %w", err)
	}
	if name := c.acme.PublicName(); name != "" {
		if err = b.Leaf.VerifyHostname(name); err != nil {
			return fmt.Errorf("the certificate the ACME server gave is not valid for %s", name)
		}
	}
	next, err := newServed(b, certificateACME, in.OrderID)
	if err != nil {
		return err
	}
	_, err = c.install(next, b)
	return err
}

func (c *InterfaceCertificate) ConfigForClient(base *tls.Config) func(*tls.ClientHelloInfo) (*tls.Config, error) {
	if c.acme == nil {
		return func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, nil }
	}
	return c.acme.ConfigForClient(base)
}

func (s *Server) acmeTarget(w http.ResponseWriter, r *http.Request, u user) *InterfaceCertificate {
	c := s.certificateToChange(w, r, u)
	if c == nil {
		return nil
	}
	if c.acme == nil {
		writeError(w, http.StatusNotFound, "the certificate is managed in the appliance")
		return nil
	}
	return c
}

func (s *Server) refuseACME(w http.ResponseWriter, r *http.Request, err error) {
	if refusal, ok := errors.AsType[*acme.RefusalError](err); ok {
		status := http.StatusUnprocessableEntity
		switch refusal.Code {
		case acme.CodeNoPublicName, acme.CodeNoHTTP, acme.CodeNotSet, acme.CodeOrdering:
			status = http.StatusConflict
		}
		writeCertificateError(w, status, refusal.Code, refusal.Message, nil)
		return
	}
	s.changeFailed(w, r, err)
}

func (s *Server) setACME(w http.ResponseWriter, r *http.Request, u user) {
	c := s.acmeTarget(w, r, u)
	if c == nil {
		return
	}
	var req acme.Request
	if !readObjectJSON(w, r, &req) {
		return
	}
	if !lockChange(w, c) {
		return
	}
	defer c.mu.Unlock()
	view, err := c.acme.Save(&req)
	if err != nil {
		s.refuseACME(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "interface certificate ordering set", "user", u.ticket.Username, "directory", view.Directory, "proof", view.Proof, "provider", view.DNSProvider)
	writeJSON(w, http.StatusAccepted, s.certificateViewOf(r.Context(), c))
}

func (s *Server) orderACME(w http.ResponseWriter, r *http.Request, u user) {
	c := s.acmeTarget(w, r, u)
	if c == nil {
		return
	}
	if !lockChange(w, c) {
		return
	}
	defer c.mu.Unlock()
	view, err := c.acme.OrderNow()
	if err != nil {
		s.refuseACME(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "interface certificate ordered", "user", u.ticket.Username, "directory", view.Directory, "proof", view.Proof)
	writeJSON(w, http.StatusAccepted, s.certificateViewOf(r.Context(), c))
}

func (s *Server) acmeProviders(w http.ResponseWriter, r *http.Request, u user) {
	c := s.certificateTarget(w, r, u)
	if c == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": acme.Providers(), "variablesListed": false})
}

func (s *Server) findCertificate(found *notifyFound) {
	if s.Certificate == nil || s.Certificate.acme == nil {
		return
	}
	msg, gaveUp := s.Certificate.acme.Failed()
	if !gaveUp {
		return
	}
	found.problems = append(found.problems, notify.Notice{
		Key: notifyCertificateKey, Severity: notify.Error, Title: "Certificate not renewed", Text: strings.TrimSpace(msg), Link: s.notifyLink("/administration/certificates"),
	})
}
