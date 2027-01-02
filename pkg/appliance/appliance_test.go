package appliance

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

var fakeTofu string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kubehenge-appliance")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeTofu = filepath.Join(dir, "tofu")
	if runtime.GOOS == "windows" {
		fakeTofu += ".exe"
	}
	build := exec.CommandContext(context.Background(), "go", "build", "-o", fakeTofu, "./testdata/tofu") //nolint:gosec // into the test's own temporary directory
	// The race detector's flags would make the fake as slow to start as the test binary.
	build.Env = append(os.Environ(), "GOFLAGS=", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building the fake tofu: %v\n%s", err, out)
		os.Exit(1)
	}
	m.Run()
	_ = os.RemoveAll(dir)
}

func settings(node string) *Settings {
	return &Settings{
		Nodes: []string{node}, ImageDatastore: "local", VMDatastore: "local-lvm", Bridge: "vmbr0",
		NodeAddresses: []string{"10.0.0.11/24"}, APIAddress: "10.0.0.10", Gateway: "10.0.0.1",
		DNSServers: []string{"10.0.0.1"}, WorkloadDatastores: []string{"local-lvm"}, WorkloadBridges: []string{"vmbr0"},
		BootstrapDatastore: "local",
	}
}

func TestASetControllerImageEndsWithItsRelease(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	a.Release = "0.8.1"
	const image = "registry.example/kubehenge@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	s := settings("pve1")
	s.ControllerImage = image
	if err := a.Apply(s, nil, passphrase, ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != StateSucceeded {
		t.Fatalf("apply: %+v", j)
	}
	if got := a.SavedSettings().ControllerImage; got != image {
		t.Errorf("under its own release the saved image is %q", got)
	}
	a.Release = "0.8.2"
	if got := a.SavedSettings().ControllerImage; got != "" {
		t.Errorf("after an upgrade the saved image is %q", got)
	}
}

func TestNodesValidated(t *testing.T) {
	t.Parallel()
	for name, nodes := range map[string][]string{
		"none":                nil,
		"twice":               {"pve1", "pve1"},
		"empty":               {""},
		"more than addresses": {"pve1", "pve2"},
	} {
		s := settings("pve1")
		s.Nodes = nodes
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Proxmox VE nodes:") {
			t.Errorf("%s: %v", name, err)
		}
	}
	s := settings("pve1")
	s.Nodes, s.NodeAddresses = []string{"pve1", "pve2", "pve3"}, []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	if err := s.Validate(); err != nil {
		t.Errorf("three nodes for three VMs: %v", err)
	}
}

func TestNetworkValidated(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*Settings)
		want   string
	}{
		"no prefix":         {func(s *Settings) { s.NodeAddresses = []string{"10.0.0.11"} }, "Node addresses: 10.0.0.11 is no IPv4 address"},
		"IPv6 node":         {func(s *Settings) { s.NodeAddresses = []string{"fd00::11/64"} }, "Node addresses: fd00::11/64 is no IPv4"},
		"network address":   {func(s *Settings) { s.NodeAddresses = []string{"10.0.0.0/24"} }, "network's own or broadcast"},
		"broadcast":         {func(s *Settings) { s.NodeAddresses = []string{"10.0.0.255/24"} }, "network's own or broadcast"},
		"outside gateway":   {func(s *Settings) { s.NodeAddresses = []string{"10.0.1.11/24"} }, "outside the gateway's network"},
		"twice":             {func(s *Settings) { s.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.11/24", "10.0.0.12/24"} }, "listed twice"},
		"two networks":      {func(s *Settings) { s.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.12/16", "10.0.0.13/24"} }, "another network"},
		"gateway":           {func(s *Settings) { s.Gateway = "gateway" }, "Gateway: an IPv4 address"},
		"API not IPv4":      {func(s *Settings) { s.APIAddress = "10.0.0.10/24" }, "API address: an IPv4 address"},
		"API a node":        {func(s *Settings) { s.APIAddress = "10.0.0.11" }, "API address: unused"},
		"API elsewhere":     {func(s *Settings) { s.APIAddress = "10.9.0.10" }, "API address: inside the nodes' network, 10.0.0.0/24"},
		"DNS":               {func(s *Settings) { s.DNSServers = []string{"dns.example"} }, "DNS servers: dns.example is no IP address"},
		"VLAN":              {func(s *Settings) { v := 4095; s.VLAN = &v }, "VLAN tag: 1 to 4094"},
		"MTU 1279":          {func(s *Settings) { s.MTU = 1279 }, "MTU: 1280 to 65520"},
		"MTU 65521":         {func(s *Settings) { s.MTU = 65521 }, "MTU: 1280 to 65520"},
		"MTU negative":      {func(s *Settings) { s.MTU = -1 }, "MTU: 1280 to 65520"},
		"pod host bits":     {func(s *Settings) { s.PodSubnets = []string{"10.244.0.1/16"} }, "Pod ranges: 10.244.0.1/16 is no network"},
		"mirror scheme":     {func(s *Settings) { s.RegistryMirrors = map[string][]string{"docker.io": {"mirror:5000"}} }, "Registry mirrors: mirror:5000"},
		"mirror registry":   {func(s *Settings) { s.RegistryMirrors = map[string][]string{"a/b": {"https://m"}} }, `Registry mirrors: "a/b"`},
		"nothing for usage": {func(s *Settings) { s.WorkloadBridges = nil }, "What clusters may use"},
		"VNet no zone":      {func(s *Settings) { s.WorkloadBridges = []string{"/web"} }, `"/web" is no bridge, write a VNet as zone/vnet`},
		"VNet two slashes":  {func(s *Settings) { s.Bridge = "evpn/web/x" }, "Bridge: choose one"},
	} {
		s := settings("pve1")
		c.change(s)
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	s := settings("pve1")
	s.APIAddress = s.Gateway
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "API address: unused") {
		t.Errorf("API address on the gateway: %v", err)
	}
	s = settings("pve1")
	s.NodeAddresses, s.Gateway, s.APIAddress = []string{"10.0.0.10/31"}, "10.0.0.11", "10.0.0.12"
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "API address: inside the nodes' network") || strings.Contains(err.Error(), "broadcast") {
		t.Errorf("a /31: %v", err)
	}
}

func TestTemplateRefreshValidated(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		refresh TemplateRefresh
		want    string
	}{
		"weekday":   {TemplateRefresh{Weekday: time.Sunday.String()}, "Template refresh day"},
		"time":      {TemplateRefresh{Time: "1:00"}, "Template refresh time: HH:MM"},
		"time zone": {TemplateRefresh{TimeZone: "Mars/Olympus"}, "Template refresh time zone"},
		"storage":   {TemplateRefresh{Storage: "elsewhere"}, "Template disks: one of the cluster storages"},
		"node":      {TemplateRefresh{Node: "pve_1"}, "Template build node"},
	} {
		s := settings("pve1")
		c.refresh.Enabled = true
		s.TemplateRefresh = &c.refresh
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	s := settings("pve1")
	s.TemplateRefresh = &TemplateRefresh{Enabled: false, Weekday: "never"}
	if err := s.Validate(); err != nil || s.RefreshesTemplates() {
		t.Errorf("switched off, the rest is not looked at: %v", err)
	}
	s.TemplateRefresh = &TemplateRefresh{Enabled: true, Weekday: "Wed", Time: "03:30", TimeZone: "Europe/Berlin", Storage: "local-lvm", CreatorBuilds: true}
	if err := s.Validate(); err != nil || !s.RefreshesTemplates() {
		t.Errorf("a full refresh: %v", err)
	}
	if !settings("pve1").RefreshesTemplates() {
		t.Error("settings saved without a refresh have it on")
	}
	for _, r := range []TemplateRefresh{{}, {Node: "pve2"}} {
		s.TemplateRefresh = &r
		r.Enabled = true
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
}

func TestModuleTemplateRefresh(t *testing.T) {
	t.Parallel()
	if got := moduleTemplateRefresh(nil, ""); len(got) != 0 {
		t.Errorf("unset: %v, want the module's defaults", got)
	}
	got := moduleTemplateRefresh(&TemplateRefresh{Enabled: true, TimeZone: "Europe/Berlin"}, "")
	want := map[string]any{"enabled": true, "creator_builds": false, "time_zone": "Europe/Berlin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	got = moduleTemplateRefresh(&TemplateRefresh{Enabled: true, Node: "pve2"}, "")
	want = map[string]any{"enabled": true, "creator_builds": false, "node": "pve2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("placement set: got %v, want %v", got, want)
	}
	off := false
	if got := moduleTemplateRefresh(&TemplateRefresh{Enabled: true, KubeadmPatches: &off}, ""); got["kubeadm_patches"] != off {
		t.Errorf("kubeadm patches switched off: %v", got)
	}
}

func TestModuleTemplateRefreshSiteZone(t *testing.T) {
	t.Parallel()
	if got := moduleTemplateRefresh(&TemplateRefresh{Enabled: true}, "Europe/Zurich"); got["time_zone"] != "Europe/Zurich" {
		t.Errorf("no zone of its own: %v, want the site's", got)
	}
	if got := moduleTemplateRefresh(&TemplateRefresh{Enabled: true, TimeZone: "UTC"}, "Europe/Zurich"); got["time_zone"] != "UTC" {
		t.Errorf("a zone of its own: %v, want it kept", got)
	}
}

func TestSettingsTimeServers(t *testing.T) {
	t.Parallel()
	host := []string{"ntp.corp.example"}
	if got := (&Settings{}).timeServers(host); !reflect.DeepEqual(got, host) {
		t.Errorf("none set: %v, want the host's", got)
	}
	own := []string{"time.example"}
	if got := (&Settings{TimeServers: own}).timeServers(host); !reflect.DeepEqual(got, own) {
		t.Errorf("set: %v, want its own", got)
	}
}

func TestClusterOIDC(t *testing.T) {
	t.Parallel()
	empty, system := "", "system:"
	for name, providers := range map[string][]OIDCProvider{
		"http issuer":    {{IssuerURL: "http://idp.example", ClientID: "k8s"}},
		"query":          {{IssuerURL: "https://idp.example/?x=1", ClientID: "k8s"}},
		"no client":      {{IssuerURL: "https://idp.example"}},
		"not a CA":       {{IssuerURL: "https://idp.example", ClientID: "k8s", CertificateAuthority: "nonsense"}},
		"issuer twice":   {{IssuerURL: "https://idp.example", ClientID: "a"}, {IssuerURL: "https://idp.example", ClientID: "b"}},
		"system: prefix": {{IssuerURL: "https://idp.example", ClientID: "k8s", GroupsPrefix: &system}},
		"nine providers": slices.Repeat([]OIDCProvider{{IssuerURL: "https://idp.example", ClientID: "k8s"}}, 9),
	} {
		s := settings("pve1")
		s.ClusterOIDC = providers
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Identity providers:") {
			t.Errorf("%s: %v", name, err)
		}
	}

	got := moduleOIDC([]OIDCProvider{
		{IssuerURL: "https://idp.example", ClientID: "k8s"},
		{IssuerURL: "https://login.example", ClientID: "lab", UsernameClaim: "sub", UsernamePrefix: &empty, Scopes: []string{"email"}},
	})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"certificate_authority":null,"client_id":"k8s","groups_claim":null,"groups_prefix":null,"issuer_url":"https://idp.example","public_issuer":false,"scopes":null,"username_claim":null,"username_prefix":null},` +
		`{"certificate_authority":null,"client_id":"lab","groups_claim":null,"groups_prefix":null,"issuer_url":"https://login.example","public_issuer":false,"scopes":["email"],"username_claim":"sub","username_prefix":""}]`
	if string(raw) != want {
		t.Fatalf("module providers = %s", raw)
	}
	if raw, err = json.Marshal(moduleOIDC(nil)); err != nil || string(raw) != "[]" {
		t.Fatalf("no providers = %s, %v", raw, err)
	}
}

const moduleLock = "provider \"registry.opentofu.org/bpg/proxmox\" {}\n"

func newAppliance(t *testing.T) (*Appliance, chan []byte) {
	t.Helper()
	ready := make(chan []byte, 1)
	module := filepath.Join(t.TempDir(), "management-cluster")
	if err := os.Mkdir(module, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, ".terraform.lock.hcl"), []byte(moduleLock), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Appliance{
		Dir:           t.TempDir(),
		KeyDir:        t.TempDir(),
		Module:        module,
		Tofu:          fakeTofu,
		ProxmoxURL:    "https://pve.example:8006",
		ProxmoxCA:     "-----BEGIN CERTIFICATE-----\n",
		Log:           slog.New(slog.DiscardHandler),
		KeyWorkFactor: 10,
		InterfaceKubeconfig: func(_ context.Context, admin []byte, endpoint, _ string) ([]byte, error) {
			return []byte("interface for " + string(admin) + " at " + endpoint), nil
		},
	}
	management := fake.NewClientset()
	a.ManagementClient = func([]byte) (kubernetes.Interface, error) { return management, nil }
	return a, ready
}

func ticket() *pve.Ticket {
	return &pve.Ticket{Username: "root@pam", Ticket: "PVE:root@pam:1", CSRF: "csrf", Issued: time.Now()}
}

func waitFor(t *testing.T, a *Appliance) *JobView {
	t.Helper()
	for {
		if j := a.Current(); j != nil && j.State != "running" {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestExtraClusterNamespacesValidated(t *testing.T) {
	t.Parallel()
	for ns, want := range map[string]string{
		"kubehenge-system": "Namespaces for clusters: kubehenge-system holds",
		"clusters":         "Namespaces for clusters: clusters is the interface's own",
		"Team A":           `Namespaces for clusters: "Team A" is not a namespace name`,
	} {
		s := settings("pve1")
		s.ExtraClusterNamespaces = []string{"team-a", ns}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ns, err, want)
		}
	}
	s := settings("pve1")
	s.ExtraClusterNamespaces = []string{"team-a", "team-a"}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "team-a is named twice") {
		t.Errorf("a namespace twice: %v", err)
	}
	s.ExtraClusterNamespaces = []string{"team-a", "team-b"}
	if err := s.Validate(); err != nil {
		t.Errorf("two teams: %v", err)
	}
}

func TestApplyPassesTheExtraClusterNamespaces(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	vars := func() string {
		t.Helper()
		j := waitFor(t, a)
		if j.State != "succeeded" {
			t.Fatalf("job = %+v", j)
		}
		raw, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	ready := func(context.Context, []byte) error { return nil }
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), ready); err != nil {
		t.Fatal(err)
	}
	if v := vars(); !strings.Contains(v, `"extraClusterNamespaces": []`) {
		t.Fatalf("tfvars without an empty list of namespaces:\n%s", v)
	}
	s := settings("pve1")
	s.ExtraClusterNamespaces = []string{"team-a"}
	if err := a.Apply(s, nil, "correct horse battery staple", ticket(), ready); err != nil {
		t.Fatal(err)
	}
	if v := vars(); !strings.Contains(v, "\"extraClusterNamespaces\": [\n      \"team-a\"\n    ]") {
		t.Fatalf("tfvars without team-a:\n%s", v)
	}
	main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
	if err != nil || !strings.Contains(string(main), "extra_cluster_namespaces = var.settings.extraClusterNamespaces") {
		t.Fatalf("main.tf: %v\n%s", err, main)
	}
	if saved := a.SavedSettings(); !slices.Equal(saved.ExtraClusterNamespaces, []string{"team-a"}) {
		t.Fatalf("saved settings = %+v", saved)
	}
}

func TestApply(t *testing.T) {
	t.Setenv("KUBEHENGE_UNRELATED_SECRET", "must not reach tofu")
	a, ready := newAppliance(t)
	if a.Ready() {
		t.Fatal("ready before any apply")
	}
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	if j.State != "succeeded" || j.User != "root@pam" {
		t.Fatalf("job = %+v", j)
	}
	if got := <-ready; string(got) != "interface for admin-kubeconfig at https://10.0.0.20:6443" {
		t.Fatalf("ready with %q", got)
	}
	if !a.Ready() {
		t.Fatal("not ready after the apply")
	}
	kc, err := os.Stat(a.KubeconfigPath())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && kc.Mode().Perm() != 0o600 {
		t.Fatalf("kubeconfig mode %v", kc.Mode())
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "Creation complete") {
		t.Fatalf("log = %q", j.Log)
	}

	main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
	if err != nil || !strings.Contains(string(main), `source = "`+filepath.ToSlash(filepath.Dir(a.Module))+`//management-cluster"`) {
		t.Fatalf("main.tf: %v\n%s", err, main)
	}
	vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
	if err != nil || !strings.Contains(string(vars), `"proxmox_endpoint": "https://pve.example:8006"`) ||
		!strings.Contains(string(vars), `"proxmox_insecure": false`) || strings.Contains(string(vars), "horse") {
		t.Fatalf("tfvars: %v\n%s", err, vars)
	}
	if s := a.SavedSettings(); s == nil || !slices.Equal(s.Nodes, []string{"pve1"}) {
		t.Fatalf("saved settings = %+v", s)
	}
	if !strings.Contains(string(vars), "\"nodes\": [\n      \"pve1\"\n    ]") {
		t.Fatalf("tfvars without the nodes:\n%s", vars)
	}

	log, err := os.ReadFile(filepath.Join(a.Dir, "fake-tofu.log"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(a.stateKeyPath())
	if err != nil {
		t.Fatal(err)
	}
	runs := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(runs) != 9 {
		t.Fatalf("tofu ran %d times: %s", len(runs), log)
	}
	for _, run := range runs {
		var rec struct {
			Args []string `json:"args"`
			Env  []string `json:"env"`
		}
		if err := json.Unmarshal([]byte(run), &rec); err != nil {
			t.Fatal(err)
		}
		env := strings.Join(rec.Env, "\n")
		for _, want := range []string{"PROXMOX_VE_AUTH_TICKET=PVE:root@pam:1", "PROXMOX_VE_CSRF_PREVENTION_TOKEN=csrf", "TF_IN_AUTOMATION=1", `passphrase = "` + string(key) + `"`} {
			if !strings.Contains(env, want) {
				t.Errorf("tofu %v ran without %s", rec.Args, want)
			}
		}
		if strings.Contains(env, "KUBEHENGE_UNRELATED_SECRET") {
			t.Errorf("tofu %v saw the appliance's own environment", rec.Args)
		}
	}
}

func TestApplyHoldsTheProvidersToTheModulesLock(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	lock, err := os.ReadFile(filepath.Join(a.Dir, "management", ".terraform.lock.hcl"))
	if err != nil || string(lock) != moduleLock {
		t.Fatalf("the root module's lock: %v\n%s", err, lock)
	}
	log, err := os.ReadFile(filepath.Join(a.Dir, "fake-tofu.log"))
	if err != nil {
		t.Fatal(err)
	}
	inits := 0
	for run := range strings.SplitSeq(strings.TrimSpace(string(log)), "\n") {
		var rec struct {
			Args []string `json:"args"`
		}
		if err := json.Unmarshal([]byte(run), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Args[0] == "init" {
			inits++
			if !slices.Contains(rec.Args, "-lockfile=readonly") {
				t.Errorf("tofu %v may change the providers' lock", rec.Args)
			}
		}
	}
	if inits == 0 {
		t.Fatal("no tofu init")
	}
}

func TestCredential(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	if _, err := a.Credential(context.Background(), "correct horse battery staple", "kubeconfig"); err == nil {
		t.Fatal("a credential before any apply")
	}
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	requirePassphrase(t, a)
	got, err := a.Credential(context.Background(), "correct horse battery staple", "kubeconfig")
	if err != nil || string(got) != "admin-kubeconfig" {
		t.Fatalf("Credential = %q, %v", got, err)
	}
	if _, err := a.Credential(context.Background(), "the wrong passphrase entirely", "kubeconfig"); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if _, err := a.Credential(context.Background(), "correct horse battery staple", "terraform.tfstate"); err == nil {
		t.Fatal("handed out something other than a credential")
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(a.etcdBackupFile("keys.json")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONFile(a.etcdBackupFile("settings.json"), EtcdBackupSettings{Target: "minio", EveryHours: 6, Keep: 2}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONFile(a.etcdBackupFile("keys.json"), etcdBackupKeys{AccessKeyID: "AKID", SecretAccessKey: "secret"}); err != nil {
		t.Fatal(err)
	}

	requirePassphrase(t, a)
	before, gone := 0, 0
	step := func(_ context.Context, j *Job) error { before++; j.Add("deleting templates"); return nil }
	refused := a.Remove("the wrong passphrase entirely", KeepBackups, ticket(), step, func(context.Context, *Job) { gone++ })
	if j := a.Current(); !errors.Is(refused, ErrPassphrase) || j.Kind == "remove" || before != 0 || gone != 0 || !a.Ready() {
		t.Fatalf("wrong passphrase: %v, job %+v, before %d, gone %d", refused, j, before, gone)
	}

	ran := len(tofuCalls(t, a))
	if err := a.Remove("correct horse battery staple", KeepBackups, ticket(), step, func(context.Context, *Job) { gone++ }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	if j.State != "succeeded" || before != 1 || gone != 1 || a.Ready() {
		t.Fatalf("remove: job %+v, before %d, gone %d, ready %v", j, before, gone, a.Ready())
	}
	destroyApplied(t, tofuCalls(t, a)[ran:])
	log, err := os.ReadFile(filepath.Join(a.Dir, "fake-tofu.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), `["state","list"]`) || strings.Contains(string(log), "protection=false") {
		t.Fatalf("a removal that keeps the backup volume did not look for it in the state, or lifted its protection:\n%s", log)
	}
	if s := a.SavedSettings(); s == nil || !slices.Equal(s.Nodes, []string{"pve1"}) {
		t.Fatal("the settings for the next setup are gone")
	}
	if a.HasState() {
		t.Fatal("the removed management cluster's state is still there")
	}
	if a.EtcdBackups().Settings != nil || a.EtcdBackupKeysStored() {
		t.Error("the removed management cluster's etcd backups are still set up")
	}
}

func compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestTemplateBuildIsRecorded(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	release := make(chan struct{})
	asked := map[string]string{"distribution": "talos", "node": "pve1"}
	if err := a.BuildTemplate(ticket(), asked, func(_ context.Context, j *Job) error { j.Add("cloning"); <-release; return errors.New("no storage") }); err != nil {
		t.Fatal(err)
	}
	cut := &Appliance{Dir: a.Dir}
	cut.LoadLast()
	if j := cut.TemplateJob(); j == nil || j.State != "failed" || j.Error != "the appliance stopped during the run" ||
		compact(t, j.Request) != `{"distribution":"talos","node":"pve1"}` {
		t.Fatalf("build cut off by a restart: %+v", j)
	}
	close(release)
	for a.TemplateJob().State == "running" {
		time.Sleep(10 * time.Millisecond)
	}
	restarted := &Appliance{Dir: a.Dir}
	restarted.LoadLast()
	j := restarted.TemplateJob()
	if j == nil || j.Kind != "template" || j.State != "failed" || j.Error != "no storage" || !slices.Equal(j.Log, []string{"cloning"}) ||
		compact(t, j.Request) != `{"distribution":"talos","node":"pve1"}` {
		t.Fatalf("restored build: %+v", j)
	}
	if restarted.Current() != nil {
		t.Fatal("a template build shows as a run of the management cluster")
	}
}

func TestApplyLogSaysWhatItLeftOut(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	if err := a.Apply(settings("long"), nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	log := strings.Join(j.Log, "\n")
	if j.State != "failed" || !strings.Contains(j.Error, "tofu apply") || !strings.Contains(log, "Creation complete") ||
		!strings.Contains(log, "The rest of tofu's output is left out of this log: bufio.Scanner: token too long") {
		t.Fatalf("job = %+v", j)
	}
}

func TestApplyFails(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	if err := a.Apply(settings("fail"), nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	if j.State != "failed" || !strings.Contains(j.Error, "tofu apply") || !strings.Contains(strings.Join(j.Log, "\n"), "node fail does not exist") {
		t.Fatalf("job = %+v", j)
	}
	if !strings.HasSuffix(j.Error, ": Error: node fail does not exist") {
		t.Errorf("the job's error = %q, want it to end on the diagnostic's summary and detail", j.Error)
	}
	if a.Ready() {
		t.Fatal("ready after a failed apply")
	}
	select {
	case <-ready:
		t.Fatal("ready called after a failed apply")
	default:
	}

	restarted := &Appliance{Dir: a.Dir}
	restarted.LoadLast()
	if j := restarted.Current(); j == nil || j.State != "failed" || len(j.Log) == 0 {
		t.Fatalf("after a restart: %+v", j)
	}
}

func TestSwitchingHAOffLastsUntilARunGetsThrough(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	apply := func(s *Settings, want string) {
		t.Helper()
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != want {
			t.Fatalf("job = %+v", j)
		}
	}
	on, off, failing := settings("pve1"), settings("pve1"), settings("pve1")
	failing.ControllerImage = "fail"
	on.ProxmoxHA = true
	if a.ReleasesHA(off) {
		t.Fatal("releases HA that was never on")
	}
	apply(on, "succeeded")
	if a.ReleasesHA(on) || !a.ReleasesHA(off) {
		t.Fatal("switching HA off releases it, keeping it on does not")
	}
	main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
	if err != nil || !strings.Contains(string(main), "proxmox_ha             = var.settings.proxmoxHA") {
		t.Fatalf("main.tf: %v\n%s", err, main)
	}
	if vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json")); err != nil || !strings.Contains(string(vars), `"proxmoxHA": true`) {
		t.Fatalf("tfvars: %v\n%s", err, vars)
	}
	apply(failing, "failed")
	if a.SavedSettings().ProxmoxHA || !a.ReleasesHA(off) {
		t.Fatal("a failed run with HA off left nothing due")
	}
	apply(off, "succeeded")
	if !a.ReleasesHA(off) {
		t.Fatal("no longer due although the release has not been made")
	}
	if err := a.HAReleased(); err != nil || a.ReleasesHA(off) {
		t.Fatalf("still due once released: %v", err)
	}
	apply(on, "succeeded")
	apply(failing, "failed")
	apply(on, "succeeded")
	if _, err := os.Stat(a.haReleasePath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a release still due with HA on: %v", err)
	}
}

func TestOfferingHARulesReachesTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	for _, offer := range []bool{true, false} {
		s := settings("pve1")
		s.OfferHARules = offer
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != "succeeded" {
			t.Fatalf("job = %+v", j)
		}
		main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
		if err != nil || !strings.Contains(string(main), "offer_ha_rules         = var.settings.offerHARules") {
			t.Fatalf("main.tf: %v\n%s", err, main)
		}
		want := fmt.Sprintf(`"offerHARules": %t`, offer)
		if vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json")); err != nil || !strings.Contains(string(vars), want) {
			t.Fatalf("tfvars without %s: %v\n%s", want, err, vars)
		}
		if a.SavedSettings().OfferHARules != offer {
			t.Fatalf("saved settings do not offer the HA rules as %t", offer)
		}
	}
}

func TestClusterSysAuditReachesTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	for _, set := range []*bool{nil, new(false), new(true)} {
		on := set == nil || *set
		s := settings("pve1")
		s.ClusterSysAudit = set
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != "succeeded" {
			t.Fatalf("job = %+v", j)
		}
		main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
		if err != nil || !strings.Contains(string(main), "cluster_sys_audit = var.settings.clusterSysAudit") {
			t.Fatalf("main.tf: %v\n%s", err, main)
		}
		vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
		if want := fmt.Sprintf(`"clusterSysAudit": %t`, on); err != nil || !strings.Contains(string(vars), want) {
			t.Fatalf("tfvars want %s: %v\n%s", want, err, vars)
		}
		if saved := a.SavedSettings(); saved.GivesClusterSysAudit() != on || (set == nil) != (saved.ClusterSysAudit == nil) {
			t.Errorf("the setting %t was not kept", on)
		}
	}
}

func TestNodeBootLogsReachTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	for _, set := range []*bool{nil, new(false), new(true)} {
		on := set == nil || *set
		s := settings("pve1")
		s.NodeBootLogs = set
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != "succeeded" {
			t.Fatalf("job = %+v", j)
		}
		main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
		if err != nil || !strings.Contains(string(main), "node_boot_logs    = var.settings.nodeBootLogs") {
			t.Fatalf("main.tf: %v\n%s", err, main)
		}
		vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
		if want := fmt.Sprintf(`"nodeBootLogs": %t`, on); err != nil || !strings.Contains(string(vars), want) {
			t.Fatalf("tfvars want %s: %v\n%s", want, err, vars)
		}
		if saved := a.SavedSettings(); saved.ReadsNodeBootLogs() != on || (set == nil) != (saved.NodeBootLogs == nil) {
			t.Errorf("the setting %t was not kept", on)
		}
	}
}

func TestAPIAuditLogReachesTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	for _, set := range []*bool{nil, new(false), new(true)} {
		on := set == nil || *set
		s := settings("pve1")
		s.APIAuditLog = set
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != "succeeded" {
			t.Fatalf("job = %+v", j)
		}
		vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
		if want := fmt.Sprintf(`"apiAuditLog": %t`, on); err != nil || !strings.Contains(string(vars), want) {
			t.Fatalf("tfvars want %s: %v\n%s", want, err, vars)
		}
		if saved := a.SavedSettings(); saved.LogsAPIAudit() != on || (set == nil) != (saved.APIAuditLog == nil) {
			t.Errorf("the setting %t was not kept", on)
		}
	}
}

func TestEtcdRestoreReachesTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	s := settings("pve1")
	s.EtcdRestore = new(true)
	if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
	if err != nil || !strings.Contains(string(main), "etcd_restore           = var.settings.etcdRestore") {
		t.Fatalf("main.tf: %v\n%s", err, main)
	}
	if vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json")); err != nil || !strings.Contains(string(vars), `"etcdRestore": true`) {
		t.Fatalf("tfvars: %v\n%s", err, vars)
	}
	if !a.SavedSettings().RestoresEtcd() {
		t.Error("the setting was not kept")
	}
}

func TestHeadlampSignInReachesTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	s := settings("pve1")
	s.HeadlampSignIn = new(true)
	if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
	if err != nil || !strings.Contains(string(main), "headlamp_sign_in       = var.settings.headlampSignIn") {
		t.Fatalf("main.tf: %v\n%s", err, main)
	}
	vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
	if err != nil || !strings.Contains(string(vars), `"headlampSignIn": true`) {
		t.Fatalf("tfvars: %v\n%s", err, vars)
	}
	if !a.SavedSettings().SignsInToHeadlamp() {
		t.Fatal("the saved settings forget the sign-in")
	}
}

func TestHeadlampActionsReachTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	s := settings("pve1")
	s.HeadlampActions = new(true)
	if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Fatalf("job = %+v", j)
	}
	main, err := os.ReadFile(filepath.Join(a.Dir, "management", "main.tf"))
	if err != nil || !strings.Contains(string(main), "headlamp_actions       = var.settings.headlampActions") {
		t.Fatalf("main.tf: %v\n%s", err, main)
	}
	vars, err := os.ReadFile(filepath.Join(a.Dir, "management", "terraform.tfvars.json"))
	if err != nil || !strings.Contains(string(vars), `"headlampActions": true`) {
		t.Fatalf("tfvars: %v\n%s", err, vars)
	}
	if !a.SavedSettings().OffersHeadlampActions() {
		t.Fatal("the saved settings forget the actions")
	}
}

func TestJobViewCarriesTheEndOfALongLog(t *testing.T) {
	t.Parallel()
	j := &Job{Kind: "apply", State: "running"}
	for i := range 600 {
		j.Add(fmt.Sprintf("line %d", i))
	}
	v := j.view()
	if len(v.Log) != shownLines || v.Log[0] != "line 100" || v.Log[len(v.Log)-1] != "line 599" || v.Lines != 600 {
		t.Fatalf("view of 600 lines: %d shown from %q, lines %d", len(v.Log), v.Log[0], v.Lines)
	}
	if len(j.Log()) != 600 {
		t.Fatal("the job's own log was cut")
	}
	short := &Job{Kind: "apply", State: "running"}
	short.Add("one")
	if v := short.view(); len(v.Log) != 1 || v.Lines != 0 {
		t.Fatalf("view of one line: %+v", v)
	}
}

func TestJobLogIsAListEvenWithoutLines(t *testing.T) {
	t.Parallel()
	a := &Appliance{Dir: t.TempDir()}
	a.job = &Job{Kind: "remove", State: "running"}
	raw, err := json.Marshal(a.Current())
	if err != nil || !strings.Contains(string(raw), `"log":[]`) {
		t.Fatalf("running job: %s, %v", raw, err)
	}
	err = os.MkdirAll(a.workdir(), 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(a.workdir(), "last-apply.json"), []byte(`{"kind":"remove","state":"failed","log":null}`), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	restarted := &Appliance{Dir: a.Dir}
	restarted.LoadLast()
	if raw, err = json.Marshal(restarted.Current()); err != nil || !strings.Contains(string(raw), `"log":[]`) {
		t.Fatalf("restored job: %s, %v", raw, err)
	}
}

func TestJSONMessageNamesTheResourceADiagnosticIsAbout(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ line, want string }{{
		line: `{"@level":"error","@message":"Error: Unable to create ACL","type":"diagnostic","diagnostic":{"summary":"Unable to create ACL","detail":"EOF","address":"module.management.proxmox_acl.clusters[\"/pool/kubehenge\"]"}}`,
		want: `error: module.management.proxmox_acl.clusters["/pool/kubehenge"]: Unable to create ACL: EOF`,
	}, {
		line: `{"@level":"warning","@message":"Warning: Deprecated","type":"diagnostic","diagnostic":{"summary":"Deprecated","detail":"use another attribute"}}`,
		want: `warning: Deprecated: use another attribute`,
	}, {
		line: `{"@level":"info","@message":"module.management.proxmox_acl.clusters: Creating...","type":"apply_start"}`,
		want: `module.management.proxmox_acl.clusters: Creating...`,
	}, {
		line: `{"@level":"warning","@message":"Warning: error waiting for network interfaces from QEMU agent","type":"diagnostic","diagnostic":{"summary":"error waiting for network interfaces from QEMU agent","detail":"received an HTTP 403 response - Reason: Permission check failed (/vms/100, VM.GuestAgent.Audit)","address":"module.management.proxmox_virtual_environment_vm.node[0]"}}`,
		want: `warning: module.management.proxmox_virtual_environment_vm.node[0]: Proxmox VE refused to list the guest agent's network addresses, since the user lacks VM.GuestAgent.Audit. The setup does not use them.`,
	}, {
		line: "  not json  ",
		want: "not json",
	}} {
		if got := jsonMessage(c.line); got != c.want {
			t.Errorf("jsonMessage(%s) = %q, want %q", c.line, got, c.want)
		}
	}
}

func TestErrorDiagnosticKeepsOnlyErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ line, want string }{{
		line: `{"@level":"error","type":"diagnostic","diagnostic":{"summary":"Unable to create pool","detail":"pool already exists","address":"module.management.proxmox_virtual_environment_pool.workload"}}`,
		want: "module.management.proxmox_virtual_environment_pool.workload: Unable to create pool: pool already exists",
	}, {
		line: `{"@level":"error","type":"diagnostic","diagnostic":{"summary":"Invalid value"}}`,
		want: "Invalid value",
	}, {
		line: `{"@level":"warning","type":"diagnostic","diagnostic":{"summary":"Deprecated","detail":"use another"}}`,
	}, {
		line: `{"@level":"info","@message":"Creating...","type":"apply_start"}`,
	}, {
		line: "not json",
	}} {
		if got := errorDiagnostic(c.line); got != c.want {
			t.Errorf("errorDiagnostic(%s) = %q, want %q", c.line, got, c.want)
		}
	}
}

func TestFailedRunCarriesEveryErrorDiagnostic(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	if err := a.Apply(settings("twofail"), nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	for _, want := range []string{"pool kubehenge exists", "storage ceph lacks import"} {
		if !strings.Contains(j.Error, want) {
			t.Errorf("the job's error %q lacks %q", j.Error, want)
		}
	}
}

func TestInterruptedApplyIsGivenTimeToWriteItsState(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no SIGINT for another process")
	}
	a, _ := newAppliance(t)
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.workdir(), "terraform.tfvars.json"), []byte(`{"settings":{"nodes":["interrupt"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.tofu(ctx, &Job{}, nil, jsonMessage, "apply", "-auto-approve") }()
	for {
		if _, err := os.Stat(filepath.Join(a.Dir, "applying")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	t.Logf("tofu ended: %v", <-done)
	if _, err := os.Stat(filepath.Join(a.Dir, "state-flushed")); err != nil {
		t.Errorf("tofu was killed before it wrote its state: %v", err)
	}
}

func TestTimeServersValidated(t *testing.T) {
	t.Parallel()
	for server, bad := range map[string]bool{
		"pool.ntp.org": false, "ntp1.example.org.": false, "192.0.2.5": false, "2001:db8::1": false,
		"http://ntp.example.org": true, "ntp example": true, "127.0.0.1": true, "169.254.1.1": true,
		"-bad.example.org": true, "ntp..example.org": true, "ntp.example.org/x": true, "": true,
	} {
		s := settings("pve1")
		s.TimeServers = []string{server}
		err := s.Validate()
		if bad != (err != nil && strings.Contains(err.Error(), "Time servers:")) {
			t.Errorf("time server %q: error %v, want refused %v", server, err, bad)
		}
	}
	s := settings("pve1")
	s.TimeServers = []string{"pool.ntp.org", "pool.ntp.org"}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Time servers: pool.ntp.org is listed twice") {
		t.Errorf("a server twice: %v", err)
	}
}

func TestTimeServersReachTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	s := settings("pve1")
	s.TimeServers = []string{"ntp.example.org"}
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	if err := a.writeConfig(s, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json"))
	if err != nil || !strings.Contains(string(raw), `"timeServers": [`+"\n      \"ntp.example.org\"") {
		t.Fatalf("variables: %s, %v", raw, err)
	}
	main, err := os.ReadFile(filepath.Join(a.workdir(), "main.tf"))
	if err != nil || !strings.Contains(string(main), "time_servers           = var.settings.timeServers") {
		t.Fatalf("root module: %s, %v", main, err)
	}
	s.TimeServers = nil
	if err = a.writeConfig(s, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
		t.Fatal(err)
	}
	if raw, _ = os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json")); !strings.Contains(string(raw), `"timeServers": []`) {
		t.Errorf("no servers must reach the module as an empty list, not null: %s", raw)
	}
}

func TestMTUBoundsAreValid(t *testing.T) {
	t.Parallel()
	for _, mtu := range []int{0, 1280, 1450, 9000, 65520} {
		s := settings("pve1")
		s.MTU = mtu
		if err := s.Validate(); err != nil {
			t.Errorf("MTU %d: %v", mtu, err)
		}
	}
}

func TestMTUReachesTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	s := settings("pve1")
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	if err := a.writeConfig(s, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json")); err != nil || !strings.Contains(string(raw), `"mtu": null`) {
		t.Errorf("an unset MTU must reach the module as null: %s, %v", raw, err)
	}
	s.MTU = 1450
	if err := a.writeConfig(s, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json")); err != nil || !strings.Contains(string(raw), `"mtu": 1450`) {
		t.Errorf("the MTU must reach the module: %s, %v", raw, err)
	}
	main, err := os.ReadFile(filepath.Join(a.workdir(), "main.tf"))
	if err != nil || !strings.Contains(string(main), "mtu                    = try(var.settings.mtu, null)") {
		t.Errorf("root module: %s, %v", main, err)
	}
}

func TestSearchDomainsValidated(t *testing.T) {
	t.Parallel()
	for domain, bad := range map[string]bool{
		"corp.example": false, "corp": false, "Site-1.Corp.example": false,
		"corp.example.": true, "corp example": true, "-corp.example": true, "corp..example": true,
		"$(reboot).example": true, "": true, "corp.example/x": true,
	} {
		s := settings("pve1")
		s.SearchDomains = []string{domain}
		err := s.Validate()
		if bad != (err != nil && strings.Contains(err.Error(), "Search domains:")) {
			t.Errorf("search domain %q: error %v, want refused %v", domain, err, bad)
		}
	}
	s := settings("pve1")
	s.SearchDomains = []string{"a.example", "a.example"}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Search domains: a.example is listed twice") {
		t.Errorf("a domain twice: %v", err)
	}
	s.SearchDomains = []string{"a.example", "b.example", "c.example", "d.example", "e.example", "f.example", "g.example"}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Search domains: at most 6") {
		t.Errorf("seven domains: %v", err)
	}
}

func TestSearchDomainsReachTheModule(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	s := settings("pve1")
	s.SearchDomains = []string{"corp.example"}
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		t.Fatal(err)
	}
	if err := a.writeConfig(s, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json"))
	if err != nil || !strings.Contains(string(raw), `"searchDomains": [`+"\n      \"corp.example\"") {
		t.Fatalf("variables: %s, %v", raw, err)
	}
	main, err := os.ReadFile(filepath.Join(a.workdir(), "main.tf"))
	if err != nil || !strings.Contains(string(main), "search_domains         = var.settings.searchDomains") {
		t.Fatalf("root module: %s, %v", main, err)
	}
	s.SearchDomains = nil
	if err = a.writeConfig(s, VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}); err != nil {
		t.Fatal(err)
	}
	if raw, _ = os.ReadFile(filepath.Join(a.workdir(), "terraform.tfvars.json")); !strings.Contains(string(raw), `"searchDomains": []`) {
		t.Errorf("no domains must reach the module as an empty list, not null: %s", raw)
	}
}

func TestFixedOnceCreated(t *testing.T) {
	t.Parallel()
	was := settings("pve1")
	for name, c := range map[string]struct {
		change func(*Settings)
		want   string
	}{
		"address changed": {func(s *Settings) { s.NodeAddresses = []string{"10.0.0.12/24"} }, "Node addresses: the nodes there keep theirs (10.0.0.11/24)"},
		"node removed":    {func(s *Settings) { s.NodeAddresses = nil }, "Node addresses:"},
		"API address":     {func(s *Settings) { s.APIAddress = "10.0.0.9" }, "API address: stays 10.0.0.10"},
		"gateway":         {func(s *Settings) { s.Gateway = "10.0.0.254" }, "Gateway: stays 10.0.0.1"},
		"VM disks":        {func(s *Settings) { s.VMDatastore = "ceph" }, "VM disks: stays local-lvm"},
		"pod ranges":      {func(s *Settings) { s.PodSubnets = []string{"10.50.0.0/16"} }, "Pod ranges: stay 10.244.0.0/16"},
		"nodes moved":     {func(s *Settings) { s.Nodes = []string{"pve2"} }, "Proxmox VE nodes: kubehenge-cp-0 stays on pve1, where the backup volume is."},
	} {
		s := settings("pve1")
		c.change(s)
		if err := s.KeepsFixed(was, []string{"pve1"}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	grown := settings("pve1")
	grown.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	grown.PodSubnets = []string{"10.244.0.0/16"}
	grown.WorkloadDatastores, grown.DNSServers, grown.Bridge = []string{"ceph"}, []string{"10.0.0.2"}, "vmbr1"
	grown.Nodes = []string{"pve1", "pve2"}
	if err := grown.KeepsFixed(was, []string{"pve1"}); err != nil {
		t.Errorf("growing to three nodes and changing what may change: %v", err)
	}

	a, ready := newAppliance(t)
	if err := a.Apply(was, nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	<-ready
	moved := settings("pve1")
	moved.NodeAddresses = []string{"10.0.0.12/24"}
	if err := a.Apply(moved, nil, "correct horse battery staple", ticket(), nil); err == nil || !strings.Contains(err.Error(), "Node addresses:") {
		t.Fatalf("moving the node of a running management cluster: %v", err)
	}
}

func TestApplyFailsWithoutAClient(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return errors.New("no client") }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != "failed" || !strings.Contains(j.Error, "the interface cannot use it: no client") {
		t.Fatalf("job = %+v", j)
	}
}

func TestOneApplyAtATime(t *testing.T) {
	t.Parallel()
	a, ready := newAppliance(t)
	done := func(_ context.Context, k []byte) error { ready <- k; return nil }
	held := settings("pve1")
	held.ControllerImage = "held"
	if err := a.Apply(held, nil, "correct horse battery staple", ticket(), done); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), done); !errors.Is(err, ErrBusy) {
		t.Fatalf("second apply: %v, want ErrBusy", err)
	}
	if _, err := LockJobs(a.Dir); !errors.Is(err, ErrBusy) {
		t.Fatalf("the updater's lock during a run: %v, want ErrBusy", err)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	unlock, err := LockJobs(a.Dir)
	if err != nil {
		t.Fatalf("the updater's lock after the run: %v", err)
	}
	defer unlock()
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), done); !errors.Is(err, ErrUpgrading) {
		t.Fatalf("apply during an upgrade: %v, want ErrUpgrading", err)
	}
}

func TestJobIsReadWhileItRunsAndEnds(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	begin := make(chan struct{})
	err := a.start(ticket(), "apply", func(_ context.Context, j *Job) error {
		<-begin
		for i := range 100 {
			j.Add(fmt.Sprint("line ", i))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			<-begin
			for a.Busy() {
				_ = a.Current()
			}
		})
	}
	close(begin)
	readers.Wait()
	if j := waitFor(t, a); j.State != "succeeded" {
		t.Errorf("state %q", j.State)
	}
}

func TestApplyRefuses(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	bad := settings("pve1")
	bad.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.12/24"}
	if err := a.Apply(bad, nil, "correct horse battery staple", ticket(), nil); err == nil {
		t.Fatal("two nodes accepted")
	}
	bad = settings("pve1")
	bad.NodeAddresses = []string{"10.0.0.11"}
	if err := a.Apply(bad, nil, "correct horse battery staple", ticket(), nil); err == nil {
		t.Fatal("an address without prefix accepted")
	}
	if a.Current() != nil {
		t.Fatal("a refused apply started a job")
	}
}

func TestRanges(t *testing.T) {
	t.Parallel()
	s := settings("pve1")
	r, err := s.ranges()
	if err != nil || r.pods[0] != "10.244.0.0/16" || r.services[0] != "10.96.0.0/12" {
		t.Fatalf("10.0.0.0/24: %+v %v", r, err)
	}
	s.NodeAddresses, s.APIAddress, s.Gateway = []string{"10.100.0.11/24"}, "10.100.0.10", "10.100.0.1"
	if r, err = s.ranges(); err != nil || r.pods[0] != "10.244.0.0/16" || r.services[0] != "172.20.0.0/16" {
		t.Fatalf("10.100.0.0/24: %+v %v", r, err)
	}
	s.NodeAddresses = []string{"10.244.3.11/16"}
	s.APIAddress, s.Gateway = "10.244.3.10", "10.244.0.1"
	if r, err = s.ranges(); err != nil || r.pods[0] != "172.21.0.0/16" {
		t.Fatalf("10.244.0.0/16: %+v %v", r, err)
	}
	s.PodSubnets, s.ServiceSubnets = []string{"192.168.0.0/16"}, []string{"192.169.0.0/16"}
	if r, err = s.ranges(); err != nil || r.pods[0] != "192.168.0.0/16" || r.services[0] != "192.169.0.0/16" {
		t.Fatalf("set ranges: %+v %v", r, err)
	}
	s.PodSubnets, s.ServiceSubnets = nil, nil
	s.NodeAddresses, s.APIAddress, s.Gateway = []string{"0.0.0.0/0"}, "10.0.0.10", "10.0.0.1"
	if _, err = s.ranges(); err == nil {
		t.Fatal("a node network covering every candidate was accepted")
	}
}

func TestEncryptionEscapesThePassphrase(t *testing.T) {
	t.Parallel()
	got := encryption(`a"b\c${d}%{e}`)
	if !strings.Contains(got, `passphrase = "a\"b\\c$${d}%%{e}"`) {
		t.Fatalf("encryption = %s", got)
	}
	if !strings.Contains(got, "enforced = true") {
		t.Fatal("encryption is not enforced")
	}
}

func TestApplyFromRefusesSettingsSavedOverSinceTheStamp(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	ready := func(context.Context, []byte) error { return nil }
	if err := a.Apply(settings("pve1"), nil, "correct horse battery staple", ticket(), ready); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	stamp := a.SettingsStamp()
	other := settings("pve1")
	other.DNSServers = []string{"10.0.0.2"}
	if err := a.Apply(other, nil, "correct horse battery staple", ticket(), ready); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	err := a.ApplyFrom(stamp, settings("pve1"), nil, "correct horse battery staple", ticket(), ready)
	if !errors.Is(err, ErrSettingsChanged) {
		t.Fatalf("ApplyFrom with a stale stamp gave %v", err)
	}
	if got := a.SavedSettings().DNSServers; len(got) != 1 || got[0] != "10.0.0.2" {
		t.Errorf("the refused save changed the saved DNS servers to %v", got)
	}
	if err := a.ApplyFrom(a.SettingsStamp(), settings("pve1"), nil, "correct horse battery staple", ticket(), ready); err != nil {
		t.Fatalf("ApplyFrom with the current stamp: %v", err)
	}
	waitFor(t, a)
}

func TestTheStampIgnoresWhatARunWorksOutItself(t *testing.T) {
	t.Parallel()
	c := newInspected(t)
	issuer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(issuer.Close)
	a, ready := newAppliance(t)
	apply := func(hosts map[string][]*x509.Certificate) string {
		t.Helper()
		a.SiteChains, a.sitePublic = fakeChains(hosts), x509.NewCertPool()
		s := settings("pve1")
		s.SiteCA, s.ClusterOIDC = c.root.pem(), []OIDCProvider{{IssuerURL: issuer.URL, ClientID: "k8s"}}
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(_ context.Context, k []byte) error { ready <- k; return nil }); err != nil {
			t.Fatal(err)
		}
		waitFor(t, a)
		<-ready
		return a.SettingsStamp()
	}
	apply(nil)
	seeded := a.SavedSettings()
	seeded.ClusterOIDC[0].PublicIssuer = true
	if err := writeJSONFile(filepath.Join(a.workdir(), "settings.json"), seeded); err != nil {
		t.Fatal(err)
	}
	before := a.SettingsStamp()
	after := apply(map[string][]*x509.Certificate{"ghcr.io": certs(c.leaf, c.intermediate)})
	if saved := a.SavedSettings(); saved.SiteBundle == "" || saved.ClusterOIDC[0].PublicIssuer {
		t.Fatalf("the second run worked out bundle %q and public issuer %v, so it proves nothing", saved.SiteBundle, saved.ClusterOIDC[0].PublicIssuer)
	}
	if after != before {
		t.Errorf("the stamp moved from %s to %s in a run that changed nothing a person set", before, after)
	}
}

func TestTheStampStaysOverAnUpgradeThatDropsTheControllerImage(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	apply := func(s *Settings) {
		t.Helper()
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != "succeeded" {
			t.Fatalf("job = %+v", j)
		}
	}
	a.Release = "0.8.0"
	s := settings("pve1")
	s.ControllerImage = "registry.example/controller:mine"
	apply(s)
	before := a.SettingsStamp()
	a.Release = "0.9.0"
	for _, when := range []string{"the upgrade", "the run that follows it"} {
		if got := a.SavedSettings().ControllerImage; got != "" {
			t.Errorf("after %s the image of the older release is still used: %s", when, got)
		}
		if got := a.SettingsStamp(); got != before {
			t.Errorf("%s moved the stamp from %s to %s", when, before, got)
		}
		apply(a.SavedSettings())
	}
	changed := a.SavedSettings()
	changed.ControllerImage = "registry.example/controller:other"
	apply(changed)
	if a.SettingsStamp() == before {
		t.Error("an image a person set did not move the stamp")
	}
}

func TestSettingsAreUnappliedAfterARunThatStoredThemAndFailed(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	apply := func(s *Settings, state string) {
		t.Helper()
		if err := a.Apply(s, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if j := waitFor(t, a); j.State != state {
			t.Fatalf("job = %+v", j)
		}
	}
	apply(settings("pve1"), "succeeded")
	changed, failing := settings("pve1"), settings("pve1")
	changed.DNSServers, failing.ControllerImage = []string{"10.0.0.2"}, "fail"
	a.NextID = func(context.Context, *pve.Ticket) (pve.NextID, error) {
		return pve.NextID{}, errors.New("no answer")
	}
	apply(changed, "failed")
	if a.SettingsUnapplied() {
		t.Error("a run that failed before it stored the settings left them shown as unapplied")
	}
	a.NextID = nil
	apply(failing, "failed")
	if !a.SettingsUnapplied() {
		t.Error("a run that stored the settings and failed left them shown as applied")
	}
	apply(settings("pve1"), "succeeded")
	if a.SettingsUnapplied() {
		t.Error("settings still unapplied after a run that got through")
	}
	if err := os.WriteFile(a.appliedPath(), []byte(`{"release":"0.1.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a.SettingsUnapplied() {
		t.Error("a record without a stamp counts as unapplied")
	}
}

func TestTheFirstRunsSettingsAreUnappliedWhenItFailsAfterStoringThem(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	failing := settings("pve1")
	failing.ControllerImage = "fail"
	if err := a.Apply(failing, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if j := waitFor(t, a); j.State != StateFailed {
		t.Fatalf("job = %+v", j)
	}
	if !a.SettingsUnapplied() {
		t.Error("a first run that stored the settings and failed left them shown as applied")
	}
}

func TestSettingsAreUnappliedByNoRecordOfAnEarlierRelease(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	if a.SettingsUnapplied() {
		t.Error("an appliance that never ran shows its settings as not applied")
	}
	failing := settings("pve1")
	failing.ControllerImage = "fail"
	if err := a.Apply(failing, nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, a)
	if err := os.WriteFile(a.appliedPath(), []byte(`{"release":"v0.8.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a.SettingsUnapplied() {
		t.Error("a record without a settings stamp shows the settings as not applied")
	}
}

func TestATruncatedStateIsNamedNotBlamedOnThePassphrase(t *testing.T) {
	t.Parallel()
	a, _ := leased(t, 0)
	if _, err := a.Credential(t.Context(), testPassphrase, "kubeconfig"); errors.Is(err, ErrPassphrase) {
		t.Fatalf("a state that parses: %v", err)
	}
	state := a.statePath()
	if err := os.WriteFile(state, []byte(`{"serial": 3, "enc`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := a.Credential(t.Context(), testPassphrase, "kubeconfig")
	if err == nil || errors.Is(err, ErrPassphrase) || !strings.Contains(err.Error(), "terraform.tfstate does not parse") || strings.Contains(err.Error(), "cp ") {
		t.Fatalf("a truncated state: %v", err)
	}
	if err = os.WriteFile(state+".backup", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = a.Credential(t.Context(), testPassphrase, "kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "cp "+state+".backup "+state) {
		t.Fatalf("a truncated state with a good copy: %v", err)
	}
}

func TestARunCutOffIsNotStillRunning(t *testing.T) {
	t.Parallel()
	now := time.Now()
	a := &Appliance{Dir: t.TempDir()}
	a.job = &Job{Kind: "apply", State: StateRunning, Started: now.Add(-time.Hour)}
	if !a.RanAt(now) {
		t.Fatal("a run under way does not count")
	}
	a.saveLog(&a.job, &JobView{Kind: "apply", State: StateRunning, Started: now.Add(-time.Hour), Log: []string{}})
	restarted := &Appliance{Dir: a.Dir}
	restarted.LoadLast()
	if restarted.RanAt(now) {
		t.Error("a run cut off by a crash still counts as running")
	}
}
