package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/kubehenge/kubehenge/pkg/release"
)

const archiveSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runIn(t, "", args...)
}

// runIn is run with the login kept in loginFile, else where the environment says.
func runIn(t *testing.T, loginFile string, args ...string) (string, error) {
	t.Helper()
	ctx := t.Context()
	if loginFile != "" {
		ctx = context.WithValue(ctx, loginFileKey{}, loginFile)
	}
	root := NewRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := Execute(ctx, root)
	return out.String(), err
}

func TestEveryCommandIsDescribed(t *testing.T) {
	t.Parallel()
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Short == "" {
			t.Errorf("%q has no short description", c.CommandPath())
		}
		if !c.HasSubCommands() && c.RunE == nil {
			t.Errorf("%q does nothing", c.CommandPath())
		}
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if f.Usage == "" {
				t.Errorf("%s --%s has no usage", c.CommandPath(), f.Name)
			}
		})
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRoot())
}

func TestReleaseKeySignsAnIndex(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "release.key")
	out, err := run(t, "release", "keygen", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("keygen printed %q, not a public key: %v", out, err)
	}
	if info, statErr := os.Stat(keyFile); statErr != nil || (os.PathSeparator == '/' && info.Mode().Perm() != privateKeyMode) {
		t.Fatalf("private key file: %v, %v", info, statErr)
	}
	if _, err = run(t, "release", "keygen", keyFile); err == nil {
		t.Fatal("keygen overwrote an existing key")
	}

	index, err := run(t, "release", "index", "--version", "1.0.0", "--url", "https://example.org/kubehenge-1.0.0.tar.gz", "--sha256", archiveSHA)
	if err != nil {
		t.Fatal(err)
	}
	indexFile := filepath.Join(dir, "index.json")
	err = os.WriteFile(indexFile, []byte(index), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = run(t, "release", "sign", keyFile, indexFile); err != nil {
		t.Fatal(err)
	}
	sig, err := fs.ReadFile(os.DirFS(dir), "index.json.sig")
	if err != nil {
		t.Fatal(err)
	}
	ix, err := release.Parse([]byte(index), string(sig), []ed25519.PublicKey{pub}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.Releases) != 1 || ix.Releases[0].Version != "1.0.0" || ix.Releases[0].Tofu != nil {
		t.Fatalf("index = %+v", ix)
	}
	if d := time.Until(ix.Expires); d <= release.Validity-time.Minute || d > release.Validity {
		t.Fatalf("the index expires %s", ix.Expires)
	}
}

// releaseKey makes a release key in dir and returns its file and public half.
func releaseKey(t *testing.T, dir, name string) (string, ed25519.PublicKey) {
	t.Helper()
	file := filepath.Join(dir, name)
	out, err := run(t, "release", "keygen", file)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		t.Fatal(err)
	}
	return file, pub
}

// releaseCommand runs a release subcommand made for the keys a build trusts.
func releaseCommand(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

// A rotation: a build trusting the old key and the new one has the index signed by both, a line
// each, and renews an expired index whichever of them signed it.
func TestReleaseKeysRotate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	oldFile, oldPub := releaseKey(t, dir, "old.key")
	nextFile, nextPub := releaseKey(t, dir, "next.key")
	_, strangerPub := releaseKey(t, dir, "stranger.key")
	keys := []ed25519.PublicKey{oldPub, nextPub}

	indexFile := filepath.Join(dir, "index.json")
	expired := `{"expires":"2020-01-01T00:00:00Z","releases":[{"version":"1.0.0","url":"https://example.org/a.tar.gz","sha256":"` + archiveSHA + `"}]}`
	if err := os.WriteFile(indexFile, []byte(expired), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := releaseCommand(t, newSignCommand(keys), oldFile, indexFile); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("signed an expired index: %v", err)
	}
	if _, err := releaseCommand(t, newSignCommand(keys), oldFile, oldFile, indexFile); err == nil {
		t.Fatal("signed with the same key twice")
	}
	if err := os.WriteFile(indexFile+".sig", []byte(release.Sign([]byte(expired), mustKey(t, oldFile))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := releaseCommand(t, newRenewCommand([]ed25519.PublicKey{strangerPub}), indexFile); err == nil {
		t.Fatal("renewed an index no trusted key signed")
	}
	renewed, err := releaseCommand(t, newRenewCommand(keys), indexFile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(indexFile, []byte(renewed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = releaseCommand(t, newSignCommand(keys), oldFile, nextFile, indexFile); err != nil {
		t.Fatal(err)
	}
	sigs, err := fs.ReadFile(os.DirFS(filepath.Dir(indexFile)), filepath.Base(indexFile)+".sig")
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(sigs), "\n"); lines != 2 {
		t.Fatalf("%d signature lines", lines)
	}
	for _, trusted := range [][]ed25519.PublicKey{{oldPub}, {nextPub}} {
		ix, err := release.Parse([]byte(renewed), string(sigs), trusted, time.Now())
		if err != nil || len(ix.Releases) != 1 {
			t.Fatalf("a build trusting one key: %+v, %v", ix, err)
		}
	}
}

func mustKey(t *testing.T, file string) ed25519.PrivateKey {
	t.Helper()
	key, _, err := readReleaseKey(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestReleaseIndexRefusesWhatItCannotPublish(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"no version":   {"--url", "https://example.org/a.tar.gz", "--sha256", archiveSHA},
		"plain http":   {"--version", "1.0.0", "--url", "http://example.org/a.tar.gz", "--sha256", archiveSHA},
		"short digest": {"--version", "1.0.0", "--url", "https://example.org/a.tar.gz", "--sha256", "abc"},
		"half of tofu": {"--version", "1.0.0", "--url", "https://example.org/a.tar.gz", "--sha256", archiveSHA, "--tofu-version", "1.10.0"},
		"missing base": {"--version", "1.0.0", "--url", "https://example.org/a.tar.gz", "--sha256", archiveSHA, "--previous", "missing.json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if out, err := run(t, append([]string{"release", "index"}, args...)...); err == nil {
				t.Fatalf("wrote an index: %s", out)
			}
		})
	}
}

func TestSignRefusesAFileWithoutASeed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keyFile, indexFile := filepath.Join(dir, "key"), filepath.Join(dir, "index.json")
	for path, content := range map[string]string{keyFile: "not a key\n", indexFile: "{}"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := run(t, "release", "sign", keyFile, indexFile)
	if err == nil || !strings.Contains(err.Error(), "no Ed25519 seed") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(indexFile + ".sig"); !os.IsNotExist(statErr) {
		t.Fatalf("a signature was written: %v", statErr)
	}
}

func TestSignTakesOnlyTheTrustedKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keyFile, indexFile := filepath.Join(dir, "release.key"), filepath.Join(dir, "index.json")
	out, err := run(t, "release", "keygen", keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		t.Fatal(err)
	}
	index := `{"expires":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","releases":[]}`
	if err = os.WriteFile(indexFile, []byte(index), 0o600); err != nil {
		t.Fatal(err)
	}
	other, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(trusted ...ed25519.PublicKey) error {
		_, signErr := releaseCommand(t, newSignCommand(trusted), keyFile, indexFile)
		return signErr
	}
	if err = sign(other); err == nil || !strings.Contains(err.Error(), "not a release key") {
		t.Fatalf("signed with a key the build does not trust: %v", err)
	}
	if _, statErr := os.Stat(indexFile + ".sig"); !os.IsNotExist(statErr) {
		t.Fatalf("a signature was written: %v", statErr)
	}
	if err = sign(other, pub); err != nil {
		t.Fatalf("refused a trusted key: %v", err)
	}
}

func TestWaitOperatorNeedsANamespace(t *testing.T) {
	t.Parallel()
	_, err := run(t, "wait", "operator")
	if err == nil || !strings.Contains(err.Error(), "namespace") {
		t.Fatalf("err = %v", err)
	}
}

func TestDiagnoseNeedsAClusterName(t *testing.T) {
	t.Parallel()
	_, err := run(t, "diagnose")
	if err == nil || !strings.Contains(err.Error(), "give the cluster's name") || !strings.Contains(err.Error(), "Usage: kubehenge diagnose NAME") {
		t.Errorf("err = %v", err)
	}
}

func TestTemplateCreateNeedsANode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"template", "create", "rke2"}, `--node is required`},
		{[]string{"template", "create", "rke2", "--node", ""}, "--node needs"},
		{[]string{"template", "create", "talos", "--node", " "}, "--node needs"},
	} {
		if _, err := run(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want %q", c.args, err, c.want)
		}
	}
}

func TestChartValuesGoToTheirCharts(t *testing.T) {
	t.Parallel()
	const digest = "@sha256:0805a5273118c436c9772bb9566d87ec558d8b25cc2ce5dc32918ecdd36f2c7c"
	options := func(values string) *controllerOptions {
		o := &controllerOptions{
			kubeRBACProxy: "ghcr.io/example/proxy:v1" + digest, kubeVipImage: "ghcr.io/example/vip:v1" + digest,
			turtlesImage: "docker.io/example/turtles:v1" + digest, turtlesCAPIImage: "registry.example.test/example/capi:v1" + digest,
			alloyImage:  "docker.io/example/alloy:v1" + digest,
			veleroImage: "docker.io/example/velero:v1" + digest, veleroPlugin: "docker.io/example/plugin:v1" + digest,
			calicoImages: []string{"quay.io/calico/node:v3.33.0" + digest}, chartValues: values,
			autoscalerImages: []string{"registry.k8s.io/autoscaling/cluster-autoscaler:v1.36.1" + digest},
		}
		for _, f := range []*string{
			&o.ccmChart, &o.csiChart, &o.csiNewestChart, &o.snapshotChart, &o.ciliumChart, &o.calicoChart, &o.headlampChart, &o.certManagerChart, &o.rancherChart,
			&o.monitoringChart, &o.lokiChart, &o.alloyChart, &o.veleroChart, &o.kyvernoChart, &o.kyvernoPolicies, &o.istioChart,
			&o.istioBaseChart, &o.istioCNIChart, &o.istioZtunnelChart, &o.traefikChart, &o.metalLBChart, &o.kubeVipChart, &o.kubeVipCloudChart,
			&o.argoCDChart, &o.fluxOperatorChart,
		} {
			*f = "https://charts.example.test/chart:1.0.0" + digest
		}
		return o
	}
	o := options(`{"cert-manager":{"image":{"tag":"v1.21.2` + digest + `"}},"istio-ztunnel":{"image":"ztunnel"},"snapshot-controller":{"controller":{}}}`)
	if err := o.parseCharts(); err != nil {
		t.Fatal(err)
	}
	if o.r.Charts.CertManager.Values["image"] == nil || o.r.Charts.IstioZtunnel.Values["image"] != "ztunnel" || o.r.Charts.CCM.Values != nil {
		t.Errorf("cert-manager %v, ztunnel %v, the CCM %v", o.r.Charts.CertManager.Values, o.r.Charts.IstioZtunnel.Values, o.r.Charts.CCM.Values)
	}
	if o.r.Charts.SnapshotController.Values["controller"] == nil {
		t.Errorf("the snapshot controller's values %v", o.r.Charts.SnapshotController.Values)
	}
	for values, want := range map[string]string{`{"certmanager":{}}`: "certmanager", `[]`: "--chart-values"} {
		if err := options(values).parseCharts(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", values, err, want)
		}
	}
}

func TestParseNetwork(t *testing.T) {
	t.Parallel()
	n, err := parseNetwork("192.0.2.50/24", "192.0.2.1", []string{"192.0.2.1", "198.51.100.53"})
	if err != nil || n.Address.String() != "192.0.2.50/24" || n.Gateway.String() != "192.0.2.1" || len(n.DNS) != 2 {
		t.Fatalf("network = %+v, %v", n, err)
	}
	for name, c := range map[string]struct {
		address, gateway string
		dns              []string
		want             string
	}{
		"address":         {"192.0.2.50", "192.0.2.1", nil, "--build-address"},
		"gateway":         {"192.0.2.50/24", "gateway", nil, "--build-gateway"},
		"gateway outside": {"192.0.2.50/24", "198.51.100.1", nil, "outside"},
		"dns":             {"192.0.2.50/24", "192.0.2.1", []string{"dns.example.org"}, "--build-dns"},
	} {
		if _, err = parseNetwork(c.address, c.gateway, c.dns); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestListenPort(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]int{":8443": 8443, "127.0.0.1:443": 443, "[::1]:": defaultHTTPSPort} {
		if got, err := listenPort(addr); err != nil || got != want {
			t.Errorf("listenPort(%q) = %d, %v; want %d", addr, got, err, want)
		}
	}
	for _, addr := range []string{"8443", ":https"} {
		if _, err := listenPort(addr); err == nil {
			t.Errorf("listenPort(%q) took it", addr)
		}
	}
}

func TestServerTimeouts(t *testing.T) {
	t.Parallel()
	bounded := newServer(":443", http.NotFoundHandler(), time.Minute)
	if bounded.ReadTimeout == 0 || bounded.WriteTimeout != time.Minute || bounded.ReadHeaderTimeout == 0 || bounded.TLSConfig.MinVersion == 0 {
		t.Fatalf("bounded server = %+v", bounded)
	}
	// A long-lived stream must not be cut, but a client still has to send its headers in time.
	open := newServer(":443", http.NotFoundHandler(), 0)
	if open.ReadTimeout != 0 || open.WriteTimeout != 0 || open.ReadHeaderTimeout == 0 || open.IdleTimeout == 0 {
		t.Fatalf("open server = %+v", open)
	}
}

func TestGroupsRefuseUnknownCommands(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"cluster", "lsit"}, `unknown command "lsit" for "kubehenge cluster": did you mean list or wait?`}, // spellchecker:disable-line
		{[]string{"cluster", "everything"}, `unknown command "everything" for "kubehenge cluster": its commands are accept-upgrade, addon, apply-addon-changes, backup, backup-schedule, backups, create, credential, delete, etcd, etcd-snapshots, export, get, gitops, health, kubeconfig, list, machine, namespace-labels, pause, pool, removed-etcd-snapshots, restore, resume, scale, timeouts, update, upgrade and wait`},
		{[]string{"appliance", "etcd-backups", "snapshot"}, `unknown command "snapshot" for "kubehenge appliance etcd-backups": did you mean snapshots?`},
		{[]string{"completion", "fissh"}, `unknown command "fissh" for "kubehenge completion": did you mean fish?`},
		{[]string{"completion", "sh"}, `unknown command "sh" for "kubehenge completion": did you mean bash, fish or zsh?`},
		{[]string{"clustr"}, `unknown command "clustr" for "kubehenge": did you mean cluster?`},
		// Cobra checks no word before --help, and a group with a run of its own is no exception.
		{[]string{"appliance", "certificate", "acme", "off", "--help"}, `unknown command "off" for "kubehenge appliance certificate acme": its commands are order and providers`},
		{[]string{"cluster", "lsit", "--help"}, `unknown command "lsit" for "kubehenge cluster": did you mean list or wait?`}, // spellchecker:disable-line
	} {
		if _, err := run(t, c.args...); err == nil || err.Error() != c.want {
			t.Errorf("%q: err = %v, want %q", c.args, err, c.want)
		}
	}
	for _, args := range [][]string{{"cluster"}, {"cluster", "--help"}, {"appliance", "certificate", "acme", "--proof", "dns-01", "--help"}} {
		out, err := run(t, args...)
		if err != nil || !strings.Contains(out, "Available Commands:") {
			t.Errorf("%q printed %q, %v; want its help", args, out, err)
		}
	}
	if out, err := run(t, "cluster", "get", "web", "--help"); err != nil || !strings.Contains(out, "Usage:") {
		t.Errorf("a command's own help after its argument printed %q, %v", out, err)
	}
}

func TestCommandsSayWhatArgumentsTheyTake(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"update", "extra"}, `kubehenge update takes no arguments, not "extra"`},
		{[]string{"cluster", "list", "a", "b"}, `kubehenge cluster list takes no arguments, not "a" "b"`},
		{[]string{"cluster", "get"}, "give the cluster's name"},
		{[]string{"cluster", "machine", "replace", "web"}, `give the cluster's name and the machine's, not "web"`},
		{[]string{"template", "create"}, "give the distribution: talos, rke2, k3s or kubeadm"},
		{[]string{"release", "sign", "key"}, `give one or more private key files, then the index, not "key"`},
	} {
		_, err := run(t, c.args...)
		if err == nil {
			t.Errorf("%q: no error", c.args)
			continue
		}
		// The usage line follows what the command takes.
		first, usage, _ := strings.Cut(err.Error(), "\nUsage: kubehenge ")
		if first != c.want || usage == "" {
			t.Errorf("%q: err = %v, want %q and a usage line", c.args, err, c.want)
		}
	}
}

func TestOnlyTheProxmoxCommandsTakeItsFlags(t *testing.T) {
	t.Parallel()
	root := NewRoot()
	for _, path := range [][]string{{"template", "create"}, {"template", "refresh"}, {"controller"}, {"serve"}, {"csi-proxy"}, {"pve-proxy"}, {"token-job"}} {
		cmd, _, err := root.Find(path)
		if err != nil || cmd.Flag("proxmox-url") == nil {
			t.Errorf("%q has no --proxmox-url: %v", path, err)
		}
	}
	for _, path := range [][]string{{"cluster", "list"}, {"release", "keygen"}, {"update"}, {"appliance", "health"}} {
		if cmd, _, err := root.Find(path); err != nil || cmd.Flag("proxmox-url") != nil {
			t.Errorf("%q takes --proxmox-url: %v", path, err)
		}
	}
}

func TestTrimNewline(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"key\n": "key", "key\r\n": "key", "key": "key", "\n": ""} {
		if got := string(trimNewline([]byte(in))); got != want {
			t.Errorf("trimNewline(%q) = %q, want %q", in, got, want)
		}
	}
}
