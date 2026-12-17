package appliance

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/certfiles"
)

const (
	InterfaceCertificateFile = "interface-certificate.pem"
	InterfaceCertificatePath = "/var/lib/kubehenge/" + InterfaceCertificateFile
	ACMEFilePrefix           = "acme-"
	ACMEFilesPattern         = "/var/lib/kubehenge/" + ACMEFilePrefix + "*"
	InterfaceCAFile          = "interface-ca.pem"
	InterfaceCAPath          = "/var/lib/kubehenge/" + InterfaceCAFile
	PublicURLFile            = "public-url"
	PublicURLPath            = "/var/lib/kubehenge/" + PublicURLFile
	HeadlampEnvFile          = "headlamp.env"
	HeadlampEnvPath          = "/var/lib/kubehenge/" + HeadlampEnvFile
	HeadlampProxyEnvFile     = "headlamp-proxy.env"
	InstallerCertificatePath = "/etc/kubehenge/tls.crt"
)

func StoredInterfaceCertificate(path string, now time.Time) (*x509.Certificate, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the stored certificate's own path
	if err != nil {
		return nil, fmt.Errorf("reading the stored certificate: %w", err)
	}
	b, err := certfiles.Read([]certfiles.File{{Name: InterfaceCertificateFile, Data: raw}}, "", nil, now)
	if err != nil {
		return nil, fmt.Errorf("reading the stored certificate: %w", err)
	}
	return b.Leaf, nil
}

func ServedCertificate(certFile, storedFile string, now time.Time) (*x509.Certificate, string, error) {
	if storedFile != "" {
		if leaf, err := StoredInterfaceCertificate(storedFile, now); err == nil {
			return leaf, storedFile, nil
		}
	}
	raw, err := os.ReadFile(certFile) //nolint:gosec // the installer's certificate
	if err != nil {
		return nil, "", fmt.Errorf("the interface's certificate: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, "", fmt.Errorf("the interface's certificate %s holds no PEM", certFile)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, "", fmt.Errorf("the interface's certificate: %w", err)
	}
	return leaf, certFile, nil
}

func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}
