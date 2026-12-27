package ui

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const proposeBody = `{"name":"web","distribution":"rke2","version":"v1.36.5+rke2r1","workerReplicas":2`

func propose(t *testing.T, b *browser, more string) proposalView {
	t.Helper()
	rec := b.do("POST", "/api/clusters/proposal", proposeBody+more+"}")
	expect(t, rec, http.StatusOK)
	var v proposalView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func asked(v *proposalView) []string {
	fields := make([]string, 0, len(v.Questions))
	for _, q := range v.Questions {
		fields = append(fields, q.Field)
	}
	return fields
}

func TestProposalWithOneChoiceOfEachIsAcceptedByCreate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.accounts.nodes = []pve.Node{{Node: "pve1", Online: true, MaxMemory: 256 << 30}}
	h.accounts.bridgeList = []pve.Bridge{{Bridge: "vmbr0", Node: "pve1", CIDR: "10.0.0.5/24", Gateway: "10.0.0.1"}}
	h.server.Probe = (&answeringOn{}).probe
	b := h.browser()
	b.signIn("dev@pve")
	v := propose(t, b, "")
	if len(v.Questions) != 0 {
		t.Fatalf("questions = %+v", v.Questions)
	}
	var network struct {
		Bridge    string   `json:"bridge"`
		Addresses []string `json:"addresses"`
		DNS       []string `json:"dnsServers"`
	}
	if err := json.Unmarshal(v.Cluster.Variables["network"], &network); err != nil {
		t.Fatal(err)
	}
	if network.Bridge != "vmbr0" || len(network.Addresses) != 1 || !slices.Equal(network.DNS, []string{"192.0.2.53"}) ||
		string(v.Cluster.Variables["storage"]) != `"local-lvm"` || v.Cluster.ControlPlaneReplicas != 1 {
		t.Errorf("proposal = %+v, network %+v", v.Cluster, network)
	}
	request, err := json.Marshal(v.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, b.do("POST", "/api/clusters", string(request)), http.StatusCreated)
}

// offeringBackups is a harness whose RKE2 class proposes a cluster with backups to "store".
func offeringBackups(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.accounts.nodes = []pve.Node{{Node: "pve1", Online: true, MaxMemory: 256 << 30}}
	h.accounts.bridgeList = []pve.Bridge{{Bridge: "vmbr0", Node: "pve1", CIDR: "10.0.0.5/24", Gateway: "10.0.0.1"}}
	h.server.Probe = (&answeringOn{}).probe
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "management"), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := `{"registryMirrors":{"docker.io":["https://hub.example"]}}`
	if err := os.WriteFile(filepath.Join(dir, "management", "settings.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	h.server.Appliance = &appliance.Appliance{Dir: dir, Log: slog.New(slog.DiscardHandler)}
	var chart []clusterv1.ClusterClass
	if err := json.Unmarshal(demoClassesJSON, &chart); err != nil {
		t.Fatal(err)
	}
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = chart[slices.IndexFunc(chart, func(c clusterv1.ClusterClass) bool { return c.Name == class.Name })].Spec.Variables
	class.Annotations[provisioner.BackupTargetsAnnotation] = `[{"name":"store","bucket":"backups"}]`
	if err := h.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestAnAssistantWithoutTrustedSettingsIsNotProposedTheStoredKey(t *testing.T) {
	t.Parallel()
	for _, trusted := range []assist.State{assist.Off, assist.Approval} {
		h := offeringBackups(t)
		key := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: h.server.Namespace, Name: provisioner.TargetKeySecretName("store"),
				Labels: map[string]string{provisioner.BackupTargetLabel: "store"},
			},
			Data: map[string][]byte{"accessKeyID": []byte("AKID"), "secretAccessKey": []byte("secret")},
		}
		if err := h.kube.Create(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		actions := []string{createClusterAction}
		if trusted != assist.Off {
			actions = append(actions, trustedAction)
		}
		a := askingOn(t, h, assist.Approval, actions...)
		status, raw, err := mcpEndpoint{h.server}.Read(t.Context(), &a.grant, http.MethodPost, "/api/clusters/proposal", []byte(proposeBody+"}"))
		var v proposalView
		if err != nil || status != http.StatusOK || json.Unmarshal(raw, &v) != nil {
			t.Fatal(status, string(raw), err)
		}
		shared := strings.Contains(string(v.Cluster.Variables["backups"]), "sharedCredential")
		q := a.ask(t, createClusterAction, &assist.Args{Body: marshalled(t, v.Cluster)})
		if shared != (trusted != assist.Off) || shared != strings.Contains(string(q.Preview), "administrators can read this backup target") {
			t.Errorf("trusted settings %s: shared %v, card %s", trusted, shared, q.Preview)
		}
	}
}

func TestAnOrdinaryProposalIsClassedAsCreationAlone(t *testing.T) {
	t.Parallel()
	h := offeringBackups(t)
	b := h.browser()
	b.signIn("dev@pve")
	h.server.finishing.Wait()
	v := propose(t, b, "")
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"rancher": "false", "backups": "store", "etcdSnapshots": "store", "registryMirrors": "hub.example"} {
		if !strings.Contains(string(v.Cluster.Variables[name]), want) {
			t.Fatalf("%s = %s, want %s in it", name, v.Cluster.Variables[name], want)
		}
	}
	made := h.server.newCluster(user{ticket: &pve.Ticket{Username: "dev@pve"}}, &v.Cluster)
	site := provisioner.RegistryMirror{Registry: "docker.io", Endpoints: []string{"https://hub.example"}}
	if got := assist.Classify(nil, made, class, site); len(got) != 1 || got[0].Action != "create_cluster" {
		t.Errorf("classed as %+v", got)
	}
	// The preview of an asked change knows the appliance's mirrors too.
	store, err := assist.NewStore(t.TempDir(), &memoryCounter{})
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(h.server.now)
	h.server.grants = store
	g, _, err := store.Add(t.Context(), &assist.NewGrant{ //nolint:gosec // a made-up token of a test
		Person: "dev@pve", Name: "laptop", Made: assist.ByKey, PVEToken: "dev@pve!assistant=secret",
		Switches: map[string]assist.State{"create_cluster": assist.Approval}, Ends: h.clock.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(v.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.server.AskChange(t.Context(), g.ID, "create_cluster", &assist.Args{Body: body}, "more"); err != nil {
		t.Errorf("asking: %v", err)
	}
}

func TestProposalAsksWhichStorage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.server.Probe = (&answeringOn{}).probe
	b := h.browser()
	b.signIn("admin@pve")
	v := propose(t, b, "")
	i := slices.IndexFunc(v.Questions, func(q proposalQuestion) bool { return q.Field == "storage" })
	if i < 0 || !slices.Equal(v.Questions[i].Answers, []string{"local-lvm", "tank"}) || v.Cluster.Variables["storage"] != nil {
		t.Fatalf("questions = %+v", v.Questions)
	}
	v = propose(t, b, `,"storage":"tank"`)
	if slices.Contains(asked(&v), "storage") || string(v.Cluster.Variables["storage"]) != `"tank"` {
		t.Errorf("answered: questions %+v, variables %s", v.Questions, v.Cluster.Variables["storage"])
	}
}

func TestProposalAsksForAddressesWhenNoneIsFree(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hosts := &answeringOn{hosts: map[netip.Addr]bool{}}
	for a := netip.MustParseAddr("10.0.0.0"); netip.MustParsePrefix("10.0.0.0/24").Contains(a); a = a.Next() {
		hosts.hosts[a] = true
	}
	h.server.Probe = hosts.probe
	b := h.browser()
	b.signIn("dev@pve")
	if got := asked(new(propose(t, b, ""))); !slices.Equal(got, []string{"endpoint", "addresses"}) {
		t.Errorf("asked %v", got)
	}
	v := propose(t, b, `,"endpoint":"10.0.0.20","addresses":["10.0.0.21-10.0.0.29"]`)
	if len(v.Questions) != 0 || string(v.Cluster.Variables["controlPlaneEndpoint"]) != `"10.0.0.20"` {
		t.Errorf("answered: %+v", v.Questions)
	}
}

func TestProposalAsksAboutAMissingTemplateAndAnswersTheRest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.accounts.nodes = []pve.Node{{Node: "pve1", Online: true, MaxMemory: 256 << 30}}
	h.accounts.bridgeList = []pve.Bridge{{Bridge: "vmbr0", Node: "pve1", CIDR: "10.0.0.5/24", Gateway: "10.0.0.1"}}
	h.server.Probe = (&answeringOn{}).probe
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Annotations[provisioner.NodeOSTemplatesAnnotation] = "rocky-10"
	if err := h.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	b.signIn("dev@pve")
	v := propose(t, b, "")
	if !slices.Equal(asked(&v), []string{"nodeOS"}) || !strings.Contains(v.Questions[0].Question, "no RKE2 VM template on AlmaLinux 10") {
		t.Fatalf("questions = %+v", v.Questions)
	}
	if v.Cluster.Version != "v1.36.5+rke2r1" || v.Cluster.Variables["network"] == nil {
		t.Errorf("proposal = %+v", v.Cluster)
	}
}

func TestProposalTakesAVersionTheNodeOSHasATemplateFor(t *testing.T) {
	t.Parallel()
	class := &clusterv1.ClusterClass{Namespace: "kubehenge-system", Name: "kubehenge-kubeadm", Annotations: map[string]string{
		provisioner.KubeadmVersionsAnnotation: `{"almalinux-10":["v1.37.1"],"rocky-10":["v1.36.5"]}`,
	}, Spec: clusterv1.ClusterClassSpec{Variables: []clusterv1.ClusterClassVariable{{Name: "nodeOS"}}}}
	h := newHarness(t, class)
	h.server.Probe = (&answeringOn{}).probe
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("POST", "/api/clusters/proposal", `{"name":"web","distribution":"kubeadm","nodeOS":"rocky-10"}`)
	expect(t, rec, http.StatusOK)
	var v proposalView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Cluster.Version != "v1.36.5" || !strings.Contains(string(v.Cluster.Variables["nodeOS"]), "rocky") {
		t.Errorf("proposal = %+v", v.Cluster)
	}
}

func TestProposalNeedsTheRightToCreate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := h.browser()
	b.signIn("viewer@pve")
	expect(t, b.do("POST", "/api/clusters/proposal", proposeBody+"}"), http.StatusForbidden)
}
