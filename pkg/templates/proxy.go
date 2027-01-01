package templates

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"strings"
)

type GuestProxy struct {
	URL      string
	NoProxy  string
	CABundle string
}

func (p *GuestProxy) Enabled() bool { return p != nil && p.URL != "" }

func (p *GuestProxy) Configured() bool { return p.Enabled() || (p != nil && p.CABundle != "") }

const CAFileEnv = "KUBEHENGE_PROXY_CA_FILE"

func ProxyFromEnvironment() (*GuestProxy, error) {
	first := func(names ...string) string {
		for _, n := range names {
			if v := os.Getenv(n); v != "" {
				return v
			}
		}
		return ""
	}
	p := &GuestProxy{}
	if address := first("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"); address != "" {
		p.URL, p.NoProxy = address, first("NO_PROXY", "no_proxy")
	}
	if file := os.Getenv(CAFileEnv); file != "" {
		pem, err := os.ReadFile(file) //nolint:gosec // the chart mounts it there
		if err != nil {
			return nil, fmt.Errorf("reading the certificate authorities: %w", err)
		}
		p.CABundle = string(pem)
	}
	return p, nil
}

const proxyDir = "proxy"

func proxyBuild(build []string) []string {
	return append([]string{"sh", path.Join(buildDir, proxyDir, "run.sh")}, build...)
}

func proxyFiles(p *GuestProxy) map[string]string {
	files := map[string]string{
		proxyDir + "/run.sh":  proxyRun(p),
		proxyDir + "/down.sh": proxyDown,
		proxyDir + "/up.sh":   proxyUp(p),
	}
	if p.CABundle != "" {
		files[proxyDir+"/ca.crt"] = p.CABundle
	}
	return files
}

func proxyRun(p *GuestProxy) string {
	takeUp := ""
	if p.Enabled() {
		takeUp = `# up.sh runs in a shell of its own, so the environment it wrote for logins is taken up here: curl,
# podman and everything the build starts go through the proxy.
. /etc/profile.d/kubehenge-proxy.sh
`
	}
	return `#!/bin/sh
dir=$(dirname "$0")
sh "${dir}/up.sh" || exit 1
` + takeUp + `"$@"
status=$?
sh "${dir}/down.sh"
exit "${status}"
`
}

//nolint:dupword // the shell's nested fi
const proxyDown = `#!/bin/sh
dir=$(dirname "$0")
sed -i '/^proxy=/d;/^proxy_username=/d;/^proxy_password=/d' /etc/dnf/dnf.conf 2> /dev/null
if [ -f /etc/sysconfig/proxy ]; then
    sed -i '/^PROXY_ENABLED=/d;/^HTTP_PROXY=/d;/^HTTPS_PROXY=/d;/^NO_PROXY=/d' /etc/sysconfig/proxy
    printf 'PROXY_ENABLED="no"\nHTTP_PROXY=""\nHTTPS_PROXY=""\nNO_PROXY=""\n' >> /etc/sysconfig/proxy
fi
sed -i '/^# kubehenge proxy$/,/^# end kubehenge proxy$/d' /etc/environment 2> /dev/null
rm -f /etc/profile.d/kubehenge-proxy.sh /etc/systemd/system/containerd.service.d/kubehenge-proxy.conf
systemctl daemon-reload 2> /dev/null
for anchor in /etc/pki/ca-trust/source/anchors /etc/pki/trust/anchors /usr/local/share/ca-certificates; do
    if [ -f "${anchor}/kubehenge-proxy.crt" ]; then
        rm -f "${anchor}/kubehenge-proxy.crt"
        removed=1
    fi
done
if [ -n "${removed}" ]; then
    if command -v update-ca-trust > /dev/null; then update-ca-trust; else update-ca-certificates; fi
fi
`

func proxyUp(p *GuestProxy) string {
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\nset -eu\ndir=$(dirname \"$0\")\n")
	if p.Enabled() {
		writeProxyUp(&sb, p)
	}
	if p.CABundle != "" {
		sb.WriteString(`for anchor in /etc/pki/ca-trust/source/anchors /etc/pki/trust/anchors /usr/local/share/ca-certificates; do
    if [ -d "${anchor}" ]; then
        cp "${dir}/ca.crt" "${anchor}/kubehenge-proxy.crt"
        break
    fi
done
if command -v update-ca-trust > /dev/null; then update-ca-trust; else update-ca-certificates; fi
systemctl try-restart containerd 2> /dev/null || true
`)
	}
	return sb.String()
}

func writeProxyUp(sb *strings.Builder, p *GuestProxy) {
	fmt.Fprintf(sb, "proxy=%s\nno_proxy=%s\n", shellQuote(p.URL), shellQuote(p.NoProxy))
	sb.WriteString("if [ -f /etc/dnf/dnf.conf ]; then\n")
	sb.WriteString("    sed -i '/^proxy=/d;/^proxy_username=/d;/^proxy_password=/d' /etc/dnf/dnf.conf\n")
	address, user, password := splitCredentials(p.URL)
	fmt.Fprintf(sb, "    printf 'proxy=%%s\\n' %s >> /etc/dnf/dnf.conf\n", shellQuote(address))
	if user != "" {
		fmt.Fprintf(sb, "    printf 'proxy_username=%%s\\nproxy_password=%%s\\n' %s %s >> /etc/dnf/dnf.conf\n", shellQuote(user), shellQuote(password))
	}
	sb.WriteString("fi\n")
	sb.WriteString(`if [ -f /etc/sysconfig/proxy ]; then
    sed -i '/^PROXY_ENABLED=/d;/^HTTP_PROXY=/d;/^HTTPS_PROXY=/d;/^NO_PROXY=/d' /etc/sysconfig/proxy
    {
        echo 'PROXY_ENABLED="yes"'
        echo "HTTP_PROXY=\"${proxy}\""
        echo "HTTPS_PROXY=\"${proxy}\""
        echo "NO_PROXY=\"${no_proxy}\""
    } >> /etc/sysconfig/proxy
fi
{
    echo '# kubehenge proxy'
    for name in HTTP_PROXY HTTPS_PROXY http_proxy https_proxy; do echo "${name}=\"${proxy}\""; done
    echo "NO_PROXY=\"${no_proxy}\""
    echo "no_proxy=\"${no_proxy}\""
    echo '# end kubehenge proxy'
} >> /etc/environment
{
    for name in HTTP_PROXY HTTPS_PROXY http_proxy https_proxy; do echo "export ${name}='${proxy}'"; done
    echo "export NO_PROXY='${no_proxy}' no_proxy='${no_proxy}'"
} > /etc/profile.d/kubehenge-proxy.sh
for name in HTTP_PROXY HTTPS_PROXY http_proxy https_proxy; do export "${name}=${proxy}"; done
export NO_PROXY="${no_proxy}" no_proxy="${no_proxy}"
# A drop-in for containerd, which crictl's pulls go through. systemd reads % as a specifier.
mkdir -p /etc/systemd/system/containerd.service.d
escaped=$(printf '%s' "${proxy}" | sed 's/%/%%/g;s/\\/\\\\/g;s/"/\\"/g')
escaped_no=$(printf '%s' "${no_proxy}" | sed 's/%/%%/g;s/\\/\\\\/g;s/"/\\"/g')
{
    echo '[Service]'
    echo "Environment=\"HTTP_PROXY=${escaped}\" \"HTTPS_PROXY=${escaped}\" \"NO_PROXY=${escaped_no}\""
} > /etc/systemd/system/containerd.service.d/kubehenge-proxy.conf
systemctl daemon-reload
`)
}

func splitCredentials(raw string) (string, string, string) {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw, "", ""
	}
	user := u.User.Username()
	password, _ := u.User.Password()
	u.User = nil
	return u.String(), user, password
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var errProxyBuild = errors.New("the proxy address is not one a bake can use")

func checkGuestProxy(p *GuestProxy) error {
	if !p.Enabled() {
		return nil
	}
	if strings.ContainsAny(p.URL+p.NoProxy, "\n\r") {
		return errProxyBuild
	}
	return nil
}

func importUserData(version string) string {
	return fmt.Sprintf("#cloud-config\nruncmd:\n  - [%s, %s, %s]\n", imagesPath, version, importFromMedium)
}

const importFromMedium = "medium"
