package installer

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// UserError is a failure in the user's terms: what is wrong, then the one thing to do.
type UserError struct {
	Cause string
	Fix   string
	// Setting is the setting at fault, which the installer offers to change. Empty for none.
	Setting string
}

func (e *UserError) Error() string {
	if e.Fix == "" {
		return e.Cause
	}
	return e.Cause + ". " + e.Fix
}

func userErr(cause, fix string) error { return &UserError{Cause: cause, Fix: fix} }

// settingErr is a userErr that names the setting at fault.
func settingErr(setting, cause, fix string) error {
	return &UserError{Cause: cause, Fix: fix, Setting: setting}
}

var (
	dnsNameRE   = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	dnsListRE   = regexp.MustCompile(`^[0-9A-Fa-f.:]+(,[0-9A-Fa-f.:]+)*$`)
	hostnameRE  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	dottedIPv4  = regexp.MustCompile(`^(\d{1,3}\.){3}\d{1,3}$`)
	colonHexRE  = regexp.MustCompile(`^[0-9A-Fa-f:]+$`)
	ipv6TailRE  = regexp.MustCompile(`^[0-9A-Fa-f:]*:[0-9A-Fa-f:]*(:\d{1,3}(\.\d{1,3}){3})?$`)
	maxPrefix4  = 32
	maxPrefix6  = 128
	digitsOnlyR = regexp.MustCompile(`^\d+$`)
)

// validAPIURL tells whether s is an https:// address of a host, an IP address or a DNS name, with
// an optional port and nothing after it.
func validAPIURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if _, err := netip.ParseAddr(u.Hostname()); err == nil {
		return true
	}
	return provisioner.ValidHostName(u.Hostname())
}

// IsIPv4 reports whether s is a dotted IPv4 address.
func IsIPv4(s string) bool {
	if !dottedIPv4.MatchString(s) {
		return false
	}
	for octet := range strings.SplitSeq(s, ".") {
		n, err := strconv.Atoi(octet)
		if err != nil || n > 255 {
			return false
		}
	}
	return true
}

// inRange reports whether s is a whole number from least to most.
func inRange(s string, least, most int) bool {
	if !digitsOnlyR.MatchString(s) || len(s) > 6 {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= least && n <= most
}

// IsIPv4CIDR reports whether s is an IPv4 address with a prefix length of 1 to 32.
func IsIPv4CIDR(s string) bool {
	addr, prefix, ok := strings.Cut(s, "/")
	return ok && IsIPv4(addr) && inRange(prefix, 1, maxPrefix4)
}

// IsIPv6 reports whether s is an IPv6 address in colon-hex form, without a zone or a dotted tail.
func IsIPv6(s string) bool {
	if !colonHexRE.MatchString(s) || !strings.Contains(s, ":") || strings.Contains(s, ":::") {
		return false
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is6()
}

// IsIPv6CIDR reports whether s is an IPv6 address with a prefix length of 1 to 128.
func IsIPv6CIDR(s string) bool {
	addr, prefix, ok := strings.Cut(s, "/")
	return ok && IsIPv6(addr) && inRange(prefix, 1, maxPrefix6)
}

// IsProxyRange reports whether s is an IPv4 or IPv6 address, with a prefix length that fits it
// when given.
func IsProxyRange(s string) bool {
	addr, prefix, hasPrefix := strings.Cut(s, "/")
	var bits int
	switch {
	case IsIPv4(addr):
		bits = maxPrefix4
	case ipv6TailRE.MatchString(addr):
		bits = maxPrefix6
	default:
		return false
	}
	return !hasPrefix || inRange(prefix, 0, bits)
}

// ValidateIPv4 checks a single IPv4 address.
func ValidateIPv4(s string) error {
	if !IsIPv4(s) {
		return errors.New("an IPv4 address, such as 192.0.2.1")
	}
	return nil
}

// Validate checks every value the options give, as the shell installer did, before anything is
// detected or changed.
func (c *Config) Validate() error {
	for _, check := range append(c.generalChecks(), c.networkChecks()...) {
		if check.bad {
			return userErr(check.cause, check.to)
		}
	}
	for _, entry := range c.TrustedProxies {
		if !IsProxyRange(entry) {
			return userErr(fmt.Sprintf("--trusted-proxy %s: use an IPv4 or IPv6 address or CIDR range, such as 192.0.2.10 or 10.0.0.0/8", entry), "")
		}
	}
	if c.Mode() == ModeInstall && c.Release != "" && c.ReleaseSHA == "" {
		sum, err := releaseChecksum(c.Release)
		if err != nil {
			return err
		}
		c.ReleaseSHA = sum
	}
	return nil
}

// releaseChecksum reads the archive's SHA-256 from the checksum file beside it, under the name the
// release publishes, as install.sh does.
func releaseChecksum(archive string) (string, error) {
	sums := strings.TrimSuffix(archive, "_linux_amd64.tar.gz") + "_SHA256SUMS"
	data, err := os.ReadFile(sums) //nolint:gosec // beside the archive the user named.
	if errors.Is(err, fs.ErrNotExist) {
		return "", userErr("--release needs --sha256, or the release's _SHA256SUMS file beside it", "")
	}
	if err != nil {
		return "", fmt.Errorf("read the checksum file: %w", err)
	}
	name := filepath.Base(archive)
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return f[0], nil
		}
	}
	return "", userErr(filepath.Base(sums)+" lists no "+name, "")
}

type optionCheck struct {
	bad       bool
	cause, to string
}

// generalChecks are the checks of the options that do not concern the container's network.
func (c *Config) generalChecks() []optionCheck {
	return []optionCheck{
		{c.Name != "" && !dnsNameRE.MatchString(c.Name), "--name is a DNS name such as kubehenge.example.org", ""},
		{c.DNS != "" && !dnsListRE.MatchString(c.DNS), "--dns is a comma-separated list of name server addresses, such as 192.0.2.53,192.0.2.54", ""},
		{c.ProxmoxURL != "" && !validAPIURL(c.ProxmoxURL), "--proxmox-url is the Proxmox VE API's https:// URL, such as https://pve.example.org:8006", ""},
		{c.ProxmoxCA != "" && c.Insecure, "--proxmox-ca and --proxmox-insecure exclude each other", ""},
		{c.Insecure && c.Certificate, "--proxmox-insecure goes with an install or --upgrade", ""},
		{len(c.TrustedProxies) > 0 && c.Certificate, "--trusted-proxy goes with an install or --upgrade", ""},
		{c.NoTrustedProxy && len(c.TrustedProxies) > 0, "--trusted-proxy and --no-trusted-proxy exclude each other", ""},
		{c.NoTrustedProxy && !c.Upgrade, "--no-trusted-proxy goes with --upgrade", ""},
		{c.NoName && (!c.Certificate || c.Name != ""), "--no-name goes with --certificate and without --name", ""},
		{c.Hostname != "" && !hostnameRE.MatchString(c.Hostname), "--hostname is a host name such as kubehenge", ""},
		{c.CertFile == "" && c.KeyFile != "", "--key needs --cert", ""},
		{c.CertFile == "" && c.CertPassphraseFile != "", "--cert-passphrase-file needs --cert", ""},
		{c.ACME.Directory != "" && c.CertFile != "", "--acme and --cert exclude each other", ""},
		{c.ACME.Directory != "" && c.Upgrade, "--acme works only with an install or --certificate", ""},
		{c.ACME.Directory != "" && c.NoName, "--acme and --no-name exclude each other", ""},
		{c.ACME.Directory == "" && c.acmeDetails(), "the --acme-* options need --acme", ""},
	}
}

// acmeDetails reports whether any option that refines --acme is given.
func (c *Config) acmeDetails() bool {
	a := c.ACME
	return a.Email != "" || a.Proof != "" || a.DirectoryCAFile != "" || a.KeyID != "" || a.HMACKeyFile != "" ||
		a.Profile != "" || a.DNSProvider != "" || a.DNSCredentialsFile != "" || len(a.Resolvers) > 0
}

// pairErrors checks each static address against its gateway, and says what is wrong or nothing.
func (c *Config) pairErrors() (string, string) {
	var v4, v6 string
	if IsIPv4CIDR(c.IP) {
		if p, err := netip.ParsePrefix(c.IP); err == nil {
			if perr := checkPair(p, c.Gateway); perr != nil {
				v4 = perr.Error()
			}
		}
	}
	if IsIPv6CIDR(c.IP6) {
		if p, err := netip.ParsePrefix(c.IP6); err == nil {
			if perr := checkPair6(p, c.Gateway6); perr != nil {
				v6 = perr.Error()
			}
		}
	}
	return v4, v6
}

// networkChecks are the checks of the container's network options.
func (c *Config) networkChecks() []optionCheck {
	pair4, pair6 := c.pairErrors()
	return []optionCheck{
		{c.IP != "" && c.IP != optDHCP && c.IP != optNone && !IsIPv4CIDR(c.IP) && !IsIPv4(c.IP), "--ip is dhcp, an IPv4 address with or without /prefix, such as 192.0.2.5/24, or none on an IPv6-only network", ""},
		{pair4 != "", "--ip and --gateway do not fit: " + pair4, ""},
		{pair6 != "", "--ip6 and --gateway6 do not fit: " + pair6, ""},
		{c.IP == optDHCP && c.Gateway != "", "--gateway goes with a static --ip", ""},
		{c.Gateway != "" && !IsIPv4(c.Gateway), "--gateway is an IPv4 address, such as 192.0.2.1", ""},
		{c.IP6 != "" && c.IP6 != optAuto && c.IP6 != optDHCP && !IsIPv6CIDR(c.IP6), "--ip6 is auto, dhcp or an IPv6 address with its prefix length, such as 2001:db8::5/64", ""},
		{c.Gateway6 != "" && !IsIPv6(c.Gateway6), "--gateway6 is an IPv6 address, such as 2001:db8::1", ""},
		{c.IP == optNone && c.IP6 == "", "--ip none needs --ip6, as the container needs an address", ""},
		{c.IP == optNone && c.Gateway != "", "--gateway goes with a static --ip", ""},
		{c.Gateway6 != "" && (c.IP6 == "" || c.IP6 == optAuto || c.IP6 == optDHCP), "--gateway6 goes with a static --ip6", ""},
		{c.VLAN != "" && !inRange(c.VLAN, 1, vlanMax), "--vlan is a VLAN tag from 1 to 4094", ""},
		{c.MTU != "" && !inRange(c.MTU, mtuMin, mtuMax), "--mtu is a number of bytes from 576 to 65535", ""},
	}
}
