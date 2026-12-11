package appliance

import (
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"slices"
	"sync"
)

// talosRoots is the file of public roots the management cluster's Talos release installs as
// /etc/ssl/certs/ca-certificates: curl's extract of Mozilla's roots, at the date siderolabs/tools
// pins for that release. Go on the nodes trusts every root in it, with no distrust dates.
//
//go:embed talosroots.crt
var talosRoots []byte

// talosRootsRelease is the Talos release whose roots the file holds, and talosRootsSHA256 the
// digest of the file as siderolabs/tools pins it for that release.
const (
	talosRootsRelease = "v1.14.8"
	talosRootsSHA256  = "e356a5219f234da64b8589947e3a6f1ed9fc0906358c8d354d804bf3c0ff2f12"
)

// nodeRootCerts are the certificates of the file that Go reads. Like the nodes' own loading of
// it, it passes over one Go cannot parse.
var nodeRootCerts = sync.OnceValue(func() []*x509.Certificate {
	var out []*x509.Certificate
	for rest := talosRoots; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return out
		}
		if c, err := x509.ParseCertificate(block.Bytes); block.Type == pemCertificate && err == nil {
			out = append(out, c)
		}
	}
})

// nodeRoots are the public roots the nodes trust.
var nodeRoots = sync.OnceValue(func() *x509.CertPool { return poolOf(nodeRootCerts()) })

// publicName says whether name is how Go's verifier names one of the nodes' public roots in an
// error: its short name or its whole subject.
func publicName(name string) bool {
	return slices.ContainsFunc(nodeRootCerts(), func(c *x509.Certificate) bool {
		return name == shortName(c) || name == c.Subject.String()
	})
}

// shortName is how Go's verifier names a certificate: its common name, else its first
// organisation, else its whole subject.
func shortName(c *x509.Certificate) string {
	switch {
	case c.Subject.CommonName != "":
		return c.Subject.CommonName
	case len(c.Subject.Organization) > 0:
		return c.Subject.Organization[0]
	}
	return c.Subject.String()
}
