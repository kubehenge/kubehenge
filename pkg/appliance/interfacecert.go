package appliance

import "github.com/kubehenge/kubehenge/pkg/certfiles"

const (
	InterfaceCertificateFile = certfiles.InterfaceCertificateFile
	InterfaceCertificatePath = certfiles.InterfaceCertificatePath
	ACMEFilePrefix           = "acme-"
	ACMEFilesPattern         = "/var/lib/kubehenge/" + ACMEFilePrefix + "*"
	InterfaceCAFile          = "interface-ca.pem"
	InterfaceCAPath          = "/var/lib/kubehenge/" + InterfaceCAFile
	PublicURLFile            = "public-url"
	PublicURLPath            = "/var/lib/kubehenge/" + PublicURLFile
	HeadlampEnvFile          = "headlamp.env"
	HeadlampEnvPath          = "/var/lib/kubehenge/" + HeadlampEnvFile
	HeadlampProxyEnvFile     = "headlamp-proxy.env"
	InstallerCertificatePath = certfiles.InstallerCertificatePath
)

var (
	StoredInterfaceCertificate = certfiles.StoredInterfaceCertificate
	ServedCertificate          = certfiles.ServedCertificate
	Fingerprint                = certfiles.Fingerprint
)
