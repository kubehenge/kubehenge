package appliance

import (
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"slices"
	"sync"
)

// Curl's extract of Mozilla's roots as Talos installs them: Go on the nodes trusts every root in it, with no distrust dates.
//
//go:embed talosroots.crt
var talosRoots []byte

const (
	talosRootsRelease = "v1.14.8"
	talosRootsSHA256  = "e356a5219f234da64b8589947e3a6f1ed9fc0906358c8d354d804bf3c0ff2f12"
)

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

var nodeRoots = sync.OnceValue(func() *x509.CertPool { return poolOf(nodeRootCerts()) })

func publicName(name string) bool {
	return slices.ContainsFunc(nodeRootCerts(), func(c *x509.Certificate) bool {
		return name == shortName(c) || name == c.Subject.String()
	})
}

func shortName(c *x509.Certificate) string {
	switch {
	case c.Subject.CommonName != "":
		return c.Subject.CommonName
	case len(c.Subject.Organization) > 0:
		return c.Subject.Organization[0]
	}
	return c.Subject.String()
}
