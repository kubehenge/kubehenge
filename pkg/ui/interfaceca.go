package ui

import (
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/certfiles"
)

const certificateApplianceCA = "appliance-ca"

const (
	applianceCAYears = 10
	noDNSName        = "invalid"
	bitsPerByte      = 8

	pemCertificate = "CERTIFICATE"
	pemPrivateKey  = "PRIVATE KEY"
)

type applianceCA struct {
	cert *x509.Certificate
	key  crypto.Signer
	pem  []byte
}

type applianceCAView struct {
	Subject     string    `json:"subject"`
	Fingerprint string    `json:"fingerprint"`
	NotAfter    time.Time `json:"notAfter"`
	Permits     []string  `json:"permits"`
	PEM         string    `json:"pem"`
}

func (ca *applianceCA) view() *applianceCAView {
	permits := slices.DeleteFunc(slices.Clone(ca.cert.PermittedDNSDomains), func(d string) bool { return d == noDNSName })
	for _, r := range ca.cert.PermittedIPRanges {
		permits = append(permits, r.IP.String())
	}
	return &applianceCAView{
		Subject: ca.cert.Subject.String(), Fingerprint: appliance.Fingerprint(ca.cert), NotAfter: ca.cert.NotAfter.UTC(),
		Permits: permits, PEM: string(ca.pem),
	}
}

func (c *InterfaceCertificate) loadCA() (*applianceCA, error) {
	if c.memory {
		return c.memCA, nil
	}
	raw, err := readIn(c.dir, appliance.InterfaceCAFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // no CA is no error
	}
	if err != nil {
		return nil, fmt.Errorf("reading the appliance's CA: %w", err)
	}
	ca := &applianceCA{}
	for block, rest := pem.Decode(raw); block != nil; block, rest = pem.Decode(rest) {
		switch block.Type {
		case pemCertificate:
			ca.cert, err = x509.ParseCertificate(block.Bytes)
			ca.pem = pem.EncodeToMemory(block)
		case pemPrivateKey:
			var key any
			if key, err = x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
				ca.key, _ = key.(crypto.Signer) //nolint:revive // a key that cannot sign is left nil, which the check below refuses
			}
		}
		if err != nil {
			return nil, fmt.Errorf("reading the appliance's CA: %w", err)
		}
	}
	if ca.cert == nil || ca.key == nil {
		return nil, errors.New("reading the appliance's CA: it lacks its certificate or key")
	}
	return ca, nil
}

func (c *InterfaceCertificate) keepCA(ca *applianceCA) error {
	if c.memory {
		c.memCA = ca
		return nil
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(ca.key)
	if err != nil {
		return fmt.Errorf("writing the CA's key: %w", err)
	}
	return c.write(appliance.InterfaceCAFile, slices.Concat(pem.EncodeToMemory(&pem.Block{Type: pemPrivateKey, Bytes: keyDER}), ca.pem))
}

func readIn(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	raw, err := root.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("in %s: %w", dir, err)
	}
	return raw, nil
}

func (c *InterfaceCertificate) caPath() string {
	return filepath.Join(c.dir, appliance.InterfaceCAFile)
}

func (c *InterfaceCertificate) forgetCA() error {
	if c.memory {
		c.memCA = nil
		return nil
	}
	if err := c.fileOps().Remove(c.caPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err //nolint:wrapcheck // the file operations name what failed
	}
	return nil
}

func newApplianceCA(old *x509.Certificate, now time.Time) (*applianceCA, error) {
	key, serial, err := newKeyAndSerial()
	if err != nil {
		return nil, err
	}
	start := now.Add(-time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Kubehenge appliance CA", Organization: []string{"Kubehenge"}},
		NotBefore: start, NotAfter: start.AddDate(applianceCAYears, 0, 0),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true,
	}
	for _, name := range old.DNSNames {
		tmpl.PermittedDNSDomains = append(tmpl.PermittedDNSDomains, strings.TrimPrefix(name, "*."))
	}
	for _, ip := range old.IPAddresses {
		bits := bitsPerByte * net.IPv6len
		if v4 := ip.To4(); v4 != nil {
			ip, bits = v4, bitsPerByte*net.IPv4len
		}
		tmpl.PermittedIPRanges = append(tmpl.PermittedIPRanges, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	// A kind without a constraint is open to every name. No name can sit under .invalid (RFC 2606).
	if len(tmpl.PermittedDNSDomains) == 0 {
		tmpl.PermittedDNSDomains = []string{noDNSName}
	}
	if len(tmpl.PermittedIPRanges) == 0 {
		tmpl.ExcludedIPRanges = []*net.IPNet{
			{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, bitsPerByte*net.IPv4len)},
			{IP: net.IPv6zero, Mask: net.CIDRMask(0, bitsPerByte*net.IPv6len)},
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("making the CA: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("reading the CA made: %w", err)
	}
	return &applianceCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: der})}, nil
}

func (c *InterfaceCertificate) signedByCA(old *x509.Certificate, now time.Time) (*certfiles.Bundle, func() error, error) {
	undo := func() error { return nil }
	if len(old.DNSNames) == 0 && len(old.IPAddresses) == 0 {
		return nil, undo, errNoNames
	}
	previous, err := c.loadCA()
	if err != nil {
		return nil, undo, err
	}
	if previous != nil {
		b, signErr := previous.sign(old, now)
		if signErr != nil {
			return nil, undo, signErr
		}
		if previous.vouches(b.Leaf, now) {
			return b, undo, nil
		}
	}
	ca, err := newApplianceCA(old, now)
	if err != nil {
		return nil, undo, err
	}
	if err = c.keepCA(ca); err != nil {
		return nil, undo, err
	}
	undo = func() error {
		if previous == nil {
			return c.forgetCA()
		}
		return c.keepCA(previous)
	}
	b, err := ca.sign(old, now)
	if err != nil {
		return nil, undo, errors.Join(err, undo())
	}
	return b, undo, nil
}

func (ca *applianceCA) sign(old *x509.Certificate, now time.Time) (*certfiles.Bundle, error) {
	tmpl, key, err := leafFor(old, now)
	if err != nil {
		return nil, err
	}
	if tmpl.NotAfter.After(ca.cert.NotAfter) {
		tmpl.NotAfter = ca.cert.NotAfter
	}
	return bundleOf(tmpl, ca.cert, ca.key, key, ca.cert)
}

func (ca *applianceCA) vouches(leaf *x509.Certificate, now time.Time) bool {
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err == nil
}

func renewDue(leaf *x509.Certificate, now time.Time) bool {
	return leaf.NotAfter.Sub(now) < leaf.NotAfter.Sub(leaf.NotBefore)/3
}

func (c *InterfaceCertificate) renewed(stored *servedCertificate, now time.Time, log *slog.Logger) *servedCertificate {
	if stored.source != certificateApplianceCA || !renewDue(stored.pair.Leaf, now) {
		return stored
	}
	b, undo, err := c.signedByCA(stored.pair.Leaf, now)
	var next *servedCertificate
	if err == nil {
		next, err = newServed(b, certificateApplianceCA, "")
	}
	if err == nil {
		err = c.store(b, certificateApplianceCA, "")
	}
	if err != nil {
		log.Error("the interface certificate was not signed again by the appliance's CA", "reason", errors.Join(err, undo()))
		return stored
	}
	return next
}

func (s *Server) makeApplianceCACertificate(w http.ResponseWriter, r *http.Request, u user) {
	c := s.certificateToChange(w, r, u)
	if c == nil {
		return
	}
	if !lockChange(w, c) {
		return
	}
	defer c.mu.Unlock()
	b, undo, err := c.signedByCA(s.namesToMake(c), s.now())
	if errors.Is(err, errNoNames) {
		writeCertificateError(w, http.StatusUnprocessableEntity, "no-names", "The served certificate has no DNS name or address, so the appliance's CA has nothing to sign for. Upload a certificate", nil)
		return
	}
	if err != nil {
		s.changeFailed(w, r, err)
		return
	}
	served, err := c.replace(b, certificateApplianceCA)
	if err != nil {
		s.changeFailed(w, r, errors.Join(err, undo()))
		return
	}
	s.changed(r, u, "interface certificate signed by the appliance's CA", served)
	writeJSON(w, http.StatusOK, s.certificateViewOf(r.Context(), c))
}
