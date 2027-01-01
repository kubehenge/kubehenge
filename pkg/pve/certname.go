package pve

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

type CertificateNameError struct {
	Host  string
	Names []string
}

func NewCertificateNameError(host string, cert *x509.Certificate) *CertificateNameError {
	return &CertificateNameError{Host: strings.Trim(host, "[]"), Names: certificateNames(cert)}
}

func (e *CertificateNameError) Error() string {
	listed := "no name or address but loopback"
	if len(e.Names) > 0 {
		listed = strings.Join(e.Names, ", ")
	}
	msg := fmt.Sprintf("Proxmox VE's certificate is valid for %s, not %s. Use a Proxmox VE URL with one of those", listed, e.Host)
	if _, err := netip.ParseAddr(e.Host); err != nil {
		return msg + ", or install a certificate for " + e.Host + " on Proxmox VE."
	}
	// Proxmox VE names in its own certificate only the first address the node's name resolves to,
	// so on a dual-stack node it is often the IPv6 one.
	return msg + ", or reissue the certificate for " + e.Host + ": make the node's name resolve to " + e.Host +
		" first, then run `pvecm updatecerts --force` and `systemctl restart pveproxy` on it."
}

func certificateNamed(err error) error {
	var mismatch x509.HostnameError
	if err == nil || !errors.As(err, &mismatch) || mismatch.Certificate == nil {
		return err
	}
	return NewCertificateNameError(mismatch.Host, mismatch.Certificate)
}

func certificateNames(cert *x509.Certificate) []string {
	var names []string
	for _, ip := range cert.IPAddresses {
		if a, ok := netip.AddrFromSlice(ip); ok && !a.Unmap().IsLoopback() {
			names = append(names, a.Unmap().String())
		}
	}
	for _, n := range cert.DNSNames {
		if !strings.EqualFold(n, "localhost") {
			names = append(names, n)
		}
	}
	return slices.Compact(names)
}
