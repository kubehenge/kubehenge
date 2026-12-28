package appliance

import "github.com/kubehenge/kubehenge/pkg/certfiles"

const (
	// InterfaceCertificateFile is certfiles', which the MCP bridge reads too.
	InterfaceCertificateFile = certfiles.InterfaceCertificateFile
	// InterfaceCertificatePath is InterfaceCertificateFile in the appliance's directory.
	InterfaceCertificatePath = certfiles.InterfaceCertificatePath
	// ACMEFilePrefix starts the name of each file in the appliance's directory that holds the
	// interface's ACME setting, progress and account. Whoever puts a certificate in place that ACME
	// must not replace removes them all with one pattern.
	ACMEFilePrefix = "acme-"
	// ACMEFilesPattern matches those files, as a shell reads it.
	ACMEFilesPattern = "/var/lib/kubehenge/" + ACMEFilePrefix + "*"
	// InterfaceCAFile holds the appliance's own CA, its key first, once an administrator had it sign
	// the interface's certificate.
	InterfaceCAFile = "interface-ca.pem"
	// InterfaceCAPath is InterfaceCAFile in the appliance's directory.
	InterfaceCAPath = "/var/lib/kubehenge/" + InterfaceCAFile
	// PublicURLFile holds the public address an administrator gave the interface after the install,
	// which it uses instead of --public-url.
	PublicURLFile = "public-url"
	// PublicURLPath is PublicURLFile in the appliance's directory.
	PublicURLPath = "/var/lib/kubehenge/" + PublicURLFile
	// HeadlampEnvFile gives Headlamp the callback address of the public address an administrator
	// set. Its unit reads it after the installer's, so it wins.
	HeadlampEnvFile = "headlamp.env"
	// HeadlampEnvPath is HeadlampEnvFile in the appliance's directory.
	HeadlampEnvPath = "/var/lib/kubehenge/" + HeadlampEnvFile
	// HeadlampProxyEnvFile gives Headlamp the proxy saved in the settings. Its unit reads it first.
	HeadlampProxyEnvFile = "headlamp-proxy.env"
	// InstallerCertificatePath is where the appliance's installer puts a certificate.
	InstallerCertificatePath = certfiles.InstallerCertificatePath
)

// The certificate the interface serves is read by certfiles, which the MCP bridge shares.
var (
	StoredInterfaceCertificate = certfiles.StoredInterfaceCertificate
	ServedCertificate          = certfiles.ServedCertificate
	Fingerprint                = certfiles.Fingerprint
)
