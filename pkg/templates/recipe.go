package templates

import (
	"embed"
	"encoding/base64"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

//go:embed el leap node
var recipeFiles embed.FS

const (
	buildDir   = "/var/lib/kubehenge-build"
	buildLog   = "/var/log/kubehenge-build.log"
	imagesPath = "/usr/libexec/kubehenge/images"
	nodePreset = "/usr/lib/systemd/system-preset/80-kubehenge.preset"
	fipsMarker = "fips"
)

const (
	cloudInit = "cloud-init"
	systemctl = "systemctl"
)

var builtCheck = []string{"sh", "-c", "cloud-init status --wait > /dev/null; test -e " + buildDir + "/built"}

type repository struct {
	id, name, baseURL string
	key               *RepositoryKey
	signedMetadata    bool
	only              []string
	vault             string
}

func (r *repository) file() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[kubehenge-%s]\nname=%s\nbaseurl=%s\nenabled=1\ngpgcheck=1\n", r.id, r.name, r.baseURL)
	if r.signedMetadata {
		sb.WriteString("repo_gpgcheck=1\n")
	}
	fmt.Fprintf(&sb, "gpgkey=file:///etc/pki/rpm-gpg/kubehenge-%s.asc\n", r.key.Name)
	if len(r.only) > 0 {
		fmt.Fprintf(&sb, "includepkgs=%s\n", strings.Join(r.only, " "))
	}
	return sb.String()
}

func keysOf(repos []*repository) []RepositoryKey {
	var keys []RepositoryKey
	for _, r := range repos {
		if !slices.ContainsFunc(keys, func(k RepositoryKey) bool { return k.Name == r.key.Name }) {
			keys = append(keys, *r.key)
		}
	}
	return keys
}

func containerdRepository(name, baseURL, vault string, key *RepositoryKey) *repository {
	const containerd = "containerd"
	return &repository{id: containerd, name: name + " (" + containerd + ")", baseURL: baseURL, key: key, only: []string{containerd, "runc"}, vault: vault}
}

const (
	RancherKeyFingerprint        = "C8CFF216455126E9B9C918BE925EA29AE257814A"
	RancherTestingKeyFingerprint = "75E0BA1CD351351DFCEFCA96BE7AD0BAC850F11B"
)

var (
	rancherKey        = &RepositoryKey{Name: "rancher", URL: "https://rpm.rancher.io/public.key", Fingerprints: []string{RancherKeyFingerprint}}
	rancherTestingKey = &RepositoryKey{Name: "rancher-testing", URL: "https://rpm-testing.rancher.io/public.key", Fingerprints: []string{RancherTestingKeyFingerprint}}
)

func kubernetesRepository(version string) *repository {
	const name = "kubernetes"
	series := minorSeries(version)
	base := "https://pkgs.k8s.io/core:/stable:/" + series + "/rpm/"
	key := &RepositoryKey{Name: name, URL: base + "repodata/repomd.xml.key", Fingerprints: []string{KubernetesPackagesKeyFingerprint}}
	return &repository{id: name, name: "Kubernetes " + series, baseURL: base, key: key, signedMetadata: true}
}

func minorSeries(v string) string {
	major, rest, _ := strings.Cut(v, ".")
	minor, _, _ := strings.Cut(rest, ".")
	return major + "." + minor
}

func recipeBuild(b *Bake, repos []*repository, keys map[string]string, dir string) (map[string]string, []string, error) {
	if b.Distribution == Kubeadm && !versionRE.MatchString(b.KubernetesVersion) {
		return nil, nil, fmt.Errorf("the Kubernetes version %q is not of the form v1.2.3", b.KubernetesVersion)
	}
	files := map[string]string{}
	if b.NodeOS.FIPS {
		files[fipsMarker] = "1\n"
	}
	if err := addRepositoryFiles(files, repos, keys); err != nil {
		return nil, nil, err
	}
	for _, d := range []string{dir, "node"} {
		if err := addRecipeFiles(files, d); err != nil {
			return nil, nil, err
		}
	}
	build := []string{"sh", path.Join(buildDir, dir, "build.sh"), string(b.Distribution)}
	if b.Distribution == Kubeadm {
		build = append(build, b.KubernetesVersion)
	}
	if b.Proxy.Configured() {
		if err := checkGuestProxy(b.Proxy); err != nil {
			return nil, nil, err
		}
		maps.Copy(files, proxyFiles(b.Proxy))
		build = proxyBuild(build)
	}
	return files, build, nil
}

func addRepositoryFiles(files map[string]string, repos []*repository, keys map[string]string) error {
	for _, r := range repos {
		files["repos/"+r.id+".repo"] = r.file()
	}
	for _, k := range keysOf(repos) {
		armoured, ok := keys[k.Name]
		if !ok {
			return fmt.Errorf("the bake needs the %s key", k.Name)
		}
		files["keys/"+k.Name+".asc"] = armoured
	}
	return nil
}

func addRecipeFiles(files map[string]string, dir string) error {
	err := fs.WalkDir(recipeFiles, dir, func(name string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		content, err := recipeFiles.ReadFile(name)
		if err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
		files[name] = string(content)
		return nil
	})
	if err != nil {
		return fmt.Errorf("reading the bake's files: %w", err)
	}
	return nil
}

const enableGuestExec = `semodule -i %[1]s
if [ -f /etc/sysconfig/qemu-ga ]; then sed -i '/^FILTER_RPC_ARGS=/s/--allow-rpcs=/--allow-rpcs=guest-exec,guest-exec-status,/' /etc/sysconfig/qemu-ga; fi
systemctl try-restart qemu-guest-agent
`

func bakeUserData(files map[string]string, build []string) (string, error) {
	cil, err := recipeFiles.ReadFile("node/kubehenge-qga.cil")
	if err != nil {
		return "", fmt.Errorf("reading the bake's files: %w", err)
	}
	const cilPath = "/run/kubehenge-qga.cil"
	var sb strings.Builder
	sb.WriteString("#cloud-config\nbootcmd:\n  - |\n")
	fmt.Fprintf(&sb, "    echo %s | base64 -d > %s\n", base64.StdEncoding.EncodeToString(cil), cilPath)
	for line := range strings.SplitSeq(strings.TrimSuffix(fmt.Sprintf(enableGuestExec, cilPath), "\n"), "\n") {
		fmt.Fprintf(&sb, "    %s\n", line)
	}
	sb.WriteString("write_files:\n")
	for _, name := range slices.Sorted(maps.Keys(files)) {
		mode := "0600"
		if path.Ext(name) == ".sh" {
			mode = "0700"
		}
		fmt.Fprintf(&sb, "  - path: %s\n    permissions: %q\n    encoding: b64\n    content: %s\n",
			path.Join(buildDir, name), mode, base64.StdEncoding.EncodeToString([]byte(files[name])))
	}
	fmt.Fprintf(&sb, "runcmd:\n  - [sh, -c, %q]\n", strings.Join(build, " ")+" 2>&1 | "+timestamped+" > "+buildLog)
	return sb.String(), nil
}

const timestamped = `while IFS= read -r line || [ -n "$line" ]; do printf '%s %s\n' "$(date -u +%H:%M:%S)" "$line"; done`

const (
	timeDaemon     = "chronyd"
	timeDaemonUnit = timeDaemon + ".service"
)

const chronyDropIns = `grep -Eq '^(include|confdir)[[:space:]]+/etc/chrony\.d' /etc/chrony.conf`

const hostClockLine = "refclock PHC /dev/ptp0 poll 2 stratum 5 refid KVM"

const hostClockCheck = `f=/etc/chrony.d/99-kubehenge-bake.conf; listed() { for _ in 1 2 3 4 5 6 7 8 9 10; do chronyc -n sources 2> /dev/null | grep -q '^#' && return 0; sleep 1; done; return 1; }; ` +
	`mkdir -p /etc/chrony.d && modprobe ptp_kvm && test -c /dev/ptp0 && echo '` + hostClockLine + `' > "$f" && systemctl restart chronyd && listed; r=$?; rm -f "$f"; systemctl restart chronyd; exit $r`

const iptablesCheck = "iptables --version | grep -q nf_tables"

const avcDenied = `! journalctl -b -k -o cat --no-pager | grep -F 'avc:  denied' && ! grep -sF 'avc:  denied' /var/log/audit/audit.log`

func nodeChecks(b *Bake) [][]string {
	checks := [][]string{
		{cloudInit, "status", "--wait"},
		active("qemu-guest-agent"),
		preset("enable qemu-guest-agent.service"),
		preset("enable " + bootLogUnit),
		active(bootLogUnit),
		preset("enable " + timeDaemonUnit),
		active(timeDaemon),
		{"sh", "-c", "chronyc tracking > /dev/null"},
		{"sh", "-c", chronyDropIns},
		{"sh", "-c", hostClockCheck},
		{systemctl, "start", "kubehenge-boot-log.service"},
		{"sh", "-c", `test "$(getenforce)" = Enforcing`},
		{"sh", "-c", "semodule -l | grep -qx kubehenge-qga"},
		{"sh", "-c", "stat -c %C /var/lib/calico | grep -q ':container_ro_file_t:'"},
		{"sh", "-c", "! touch /usr/kubehenge 2> /dev/null"},
		{"sh", "-c", "modinfo br_netfilter > /dev/null"},
		{"sh", "-c", `test -d "/var/log/journal/$(cat /etc/machine-id)"`},
	}
	switch b.Distribution {
	case RKE2, K3s:
		checks = append(checks,
			[]string{"sh", "-c", fmt.Sprintf("rpm -q %[1]s-selinux container-selinux > /dev/null && semodule -l | grep -qx %[1]s", b.Distribution)},
			[]string{"sh", "-c", "touch /usr/local/.kubehenge && rm /usr/local/.kubehenge"},
		)
		if _, r, err := ReleaseOf(b.NodeOS); err == nil && r.Mode == ImageMode && b.Distribution == RKE2 {
			checks = append(checks, []string{"sh", "-c", "stat -L -c %C /opt/cni/bin | grep -q ':container_file_t:'"}, preset("enable kubehenge-rke2.service"))
		}
		if b.Distribution == RKE2 {
			checks = append(checks,
				[]string{"sh", "-c", iptablesCheck},
				[]string{"sh", "-c", "! getent passwd etcd > /dev/null || { grep -q '^etcd:' /etc/passwd && grep -q '^etcd:' /etc/group; }"},
			)
		}
	case Kubeadm:
		checks = append(checks,
			[]string{"sh", "-c", `test "$(kubeadm version -o short)" = ` + b.KubernetesVersion},
			[]string{"sh", "-c", "grep -q 'SystemdCgroup = true' /etc/containerd/config.toml && grep -q 'enable_selinux = true' /etc/containerd/config.toml && grep -q 'certs.d' /etc/containerd/config.toml && ! grep -q 'use_local_image_pull = false' /etc/containerd/config.toml"},
			[]string{"sh", "-c", "test -d /sys/module/br_netfilter && test -d /sys/module/nf_conntrack"},
			[]string{"sh", "-c", "grep -qx '      type: spc_t' /etc/kubernetes/patches/etcd+strategic.yaml"},
			[]string{systemctl, "is-enabled", "kubelet"},
			[]string{"sh", "-c", "grep -qx 'enable containerd.service' " + nodePreset + " && grep -qx 'enable kubelet.service' " + nodePreset},
			[]string{"sh", "-c", "touch /opt/cni/bin/.kubehenge && rm /opt/cni/bin/.kubehenge && test -x /opt/cni/bin/loopback"},
			active("containerd"),
			[]string{"sh", "-c", iptablesCheck},
			[]string{"sh", "-c", "crictl images | grep -q kube-apiserver"},
			[]string{"sh", "-c", `grep -qF "$(kubeadm config images list --kubernetes-version ` + b.KubernetesVersion + ` | grep /pause:)" /etc/containerd/config.toml`},
		)
		if _, r, err := ReleaseOf(b.NodeOS); err == nil && r.Mode == ImageMode {
			checks = append(checks, preset("enable ostree-state-overlay@.service opt"))
		}
	case Talos:
	}
	if b.NodeOS.FIPS {
		checks = append(checks, fipsChecks...)
	}
	return append(checks, []string{"sh", "-c", avcDenied})
}

var fipsChecks = [][]string{
	{"sh", "-c", `grep -qw fips=1 /proc/cmdline && test "$(cat /proc/sys/crypto/fips_enabled)" = 1`},
	{"sh", "-c", `lsinitrd -m "/usr/lib/modules/$(uname -r)/initramfs.img" | grep -qx fips`},
	{"sh", "-c", `lsinitrd -m "/usr/lib/modules/$(uname -r)/initramfs.img" | grep -qx kubehenge-fips-boot`},
	{"sh", "-c", `journalctl -b -o cat -u dracut-pre-pivot.service | grep -q 'All initrd crypto checks done'`},
	{"sh", "-c", `test "$(update-crypto-policies --show)" = FIPS`},
	{"sh", "-c", "test -e /usr/lib64/ossl-modules/fips.so"},
}

func active(unit string) []string {
	return []string{systemctl, "is-active", unit}
}

func preset(line string) []string {
	return []string{"grep", "-qx", line, nodePreset}
}

var nodeCleanup = [][]string{
	{cloudInit, "clean", "--logs", "--seed", "--machine-id", "--configs", "all"},
	{"sh", "-c", "journalctl --rotate > /dev/null && journalctl --vacuum-time=1s > /dev/null"},
	{systemctl, "stop", bootLogUnit},
	{"rm", "-rf", "/var/log/kubehenge"},
	{"fstrim", "--all"},
	{"sync"},
}
