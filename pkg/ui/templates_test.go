package ui

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// withTemplates makes the harness an appliance with a management cluster and three templates: two
// builds of RKE2's on the default node OS, and one of kubeadm at v1.36.5.
func withTemplates(t *testing.T, h *harness) {
	t.Helper()
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	h.accounts.members = []pve.Member{
		{VMID: 9001, Node: "pve1", Type: "qemu", Name: "kubehenge-rke2-almalinux-10-build-202610010000", Template: 1, Tags: "build-202610010000;kubehenge;rke2-almalinux-10"},
		{VMID: 9004, Node: "pve1", Type: "qemu", Name: "kubehenge-rke2-almalinux-10-build-202610150000", Template: 1, Tags: "build-202610150000;kubehenge;rke2-almalinux-10", Notes: templates.Notes("Kubehenge template", templates.Hardware{CPUType: "host", SSD: true}, nil)},
		{VMID: 9002, Node: "pve1", Type: "qemu", Name: "kubehenge-kubeadm-v1.36.5-almalinux-10-build-202610010000", Template: 1, Tags: "build-202610010000;kubeadm-v1.36.5-almalinux-10;kubehenge"},
		{VMID: 9003, Node: "pve1", Type: "qemu", Name: "being-built", Template: 0},
	}
}

// templateBuildEnded waits until the appliance no longer reports a template build as running. It
// has no clock of its own: a build records itself on disk first, which a busy machine stretches past
// any fixed wait, and the test run's timeout ends a build that never ends.
func templateBuildEnded(a *appliance.Appliance) *appliance.JobView {
	for {
		if job := a.TemplateJob(); job == nil || job.State != appliance.StateRunning {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A template whose tags name no line is an old build no new machine is cloned from, and never a
// Talos one.
func TestTemplateOfNoLineIsUnused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	h.accounts.members = append(h.accounts.members,
		pve.Member{VMID: 9010, Node: "pve1", Type: "qemu", Name: "kubehenge-rke2-almalinux-10", Template: 1, Tags: "kubehenge;rke2;os-almalinux-10"},
		pve.Member{VMID: 9011, Node: "pve1", Type: "qemu", Name: "kubehenge-talos-v1.12.0", Template: 1, Tags: "kubehenge;talos-v1.12.0"})
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/templates", "")
	expect(t, rec, http.StatusOK)
	var got templatesView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	unused := map[int]bool{}
	for _, v := range got.Templates {
		unused[v.VMID] = v.Unused
	}
	if !unused[9010] || unused[9011] || unused[9001] || unused[9002] {
		t.Errorf("unused = %v", unused)
	}
}

func TestTemplatesListedWithTheClustersThatNeedThem(t *testing.T) {
	t.Parallel()
	// Its nodes went to the build of 1 October. The newer one is not offered by its node image time.
	one := cluster("default", "one")
	one.Annotations = map[string]string{"kubehenge.dev/node-image": "2026-10-10T00:00:00Z"}
	h := newHarness(t, one)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/templates", "")
	expect(t, rec, http.StatusOK)
	var got templatesView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	ids := make([]int, 0, len(got.Templates))
	for _, v := range got.Templates {
		ids = append(ids, v.VMID)
	}
	if !slices.Equal(ids, []int{9002, 9004, 9001}) || got.Templates[0].InUse != "" || got.Templates[0].Line != "kubehenge-kubeadm-v1.36.5-almalinux-10" ||
		got.Templates[0].NodeOS != "AlmaLinux 10" || len(got.NodeOSes) != len(templates.NodeOSes()) ||
		got.Templates[1].InUse != "" || !got.Templates[1].Newest || got.Templates[1].Build != "build-202610150000" ||
		got.Templates[1].Hardware == nil || *got.Templates[1].Hardware != (hardwareView{CPUType: "host", SSD: true}) || got.Templates[2].Hardware != nil ||
		got.Templates[2].InUse != "default/one" || got.Templates[2].Newest || got.Refresh != nil {
		t.Fatalf("templates = %s", rec.Body)
	}

	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("GET", "/api/templates", ""), http.StatusForbidden)
}

// Rolling a build out asks each cluster on its line that runs an older build to move, through the
// annotation kubectl writes too. A line no cluster uses, or a cluster that is busy, says why.
func TestTemplateRollsOutToTheClustersOnItsLine(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	one.Annotations = map[string]string{"kubehenge.dev/node-image": "2026-10-10T00:00:00Z"}
	one.Status = clusterv1.ClusterStatus{
		Conditions: []metav1.Condition{
			{Type: clusterv1.AvailableCondition, Status: metav1.ConditionTrue},
			{Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionTrue},
		},
		ControlPlane: &clusterv1.ClusterControlPlaneStatus{DesiredReplicas: new(int32), UpToDateReplicas: new(int32)},
	}
	h := newHarness(t, one)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(context.Background(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	builds, err := provisioner.NodeImageBuilds{templates.LineKey([]string{"kubehenge", "rke2-almalinux-10"}): {time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	class.Annotations[provisioner.NodeImageBuildsAnnotation] = builds
	if err = h.kube.Update(context.Background(), class); err != nil {
		t.Fatal(err)
	}
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/templates", "")
	expect(t, rec, http.StatusOK)
	var got templatesView
	if err = json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	rollout := map[int]*rolloutView{}
	for _, v := range got.Templates {
		rollout[v.VMID] = v.Rollout
	}
	if r := rollout[9004]; r == nil || r.Why != "" || !slices.Equal(r.Clusters, []string{"default/one"}) || rollout[9002] != nil ||
		rollout[9001] == nil || rollout[9001].Why == "" {
		t.Fatalf("rollout = %s", rec.Body)
	}
	expect(t, a.do("POST", "/api/templates/9002/rollout", ""), http.StatusConflict)
	expect(t, a.do("POST", "/api/templates/9001/rollout", ""), http.StatusConflict)
	expect(t, a.do("POST", "/api/templates/42/rollout", ""), http.StatusNotFound)
	expect(t, a.do("POST", "/api/templates/9004/rollout", ""), http.StatusAccepted)
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(context.Background(), client.ObjectKeyFromObject(one), c); err != nil {
		t.Fatal(err)
	}
	if c.Annotations["kubehenge.dev/node-image-rollout"] != "build-202610150000" {
		t.Fatalf("annotations = %v", c.Annotations)
	}
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("POST", "/api/templates/9004/rollout", ""), http.StatusForbidden)
}

// A template on a node that is down is reported beside the list, which still holds the others.
func TestTemplatesOnADownNodeAreReportedAndFailNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	withTemplates(t, h)
	h.accounts.members = append(h.accounts.members,
		pve.Member{VMID: 9010, Node: "pve2", Type: "qemu", Name: "kubehenge-talos-v1.14.4", Tags: "kubehenge;talos-v1.14.4", Down: true},
		pve.Member{VMID: 9009, Node: "pve3", Type: "qemu", Tags: "kubehenge", Down: true})
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/templates", "")
	expect(t, rec, http.StatusOK)
	var got templatesView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []downTemplateView{{VMID: 9009, Node: "pve3"}, {VMID: 9010, Node: "pve2", Name: "kubehenge-talos-v1.14.4"}}
	if !slices.Equal(got.Down, want) || len(got.Templates) != 3 {
		t.Fatalf("down = %+v with %d templates, want %+v with 3", got.Down, len(got.Templates), want)
	}
	if rec = a.do("DELETE", "/api/templates/9010", ""); rec.Code != http.StatusNotFound {
		t.Errorf("deleting a template on a down node gave %d, want 404", rec.Code)
	}
}

// A build the controller recorded as older than the previous build is marked on the page, and
// no cluster is shown cloning from it.
func TestTemplateWithAnOlderKernelIsMarkedOlder(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	one.Annotations = map[string]string{"kubehenge.dev/node-image": "2026-12-10T00:00:00Z"}
	h := newHarness(t, one)
	withTemplates(t, h)
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(context.Background(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Annotations["kubehenge.dev/node-image-older"] = `{"` + templates.LineKey([]string{"kubehenge", "rke2-almalinux-10"}) + `":["2026-10-15T00:00:00Z"]}`
	if err := h.kube.Update(context.Background(), class); err != nil {
		t.Fatal(err)
	}
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/templates", "")
	expect(t, rec, http.StatusOK)
	var got templatesView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	older := map[int]bool{}
	for _, v := range got.Templates {
		older[v.VMID] = v.Older
	}
	if !older[9004] || older[9001] || older[9002] {
		t.Errorf("older builds = %v, want only 9004", older)
	}
	for _, v := range got.Templates {
		if v.VMID == 9004 && v.InUse != "" {
			t.Errorf("%s clones from the older build", v.InUse)
		}
	}
}

func TestTemplatesOnlyInAnApplianceWithItsManagementCluster(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("GET", "/api/templates", ""), http.StatusNotFound)

	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	h.server.activeKube.Store(nil)
	expect(t, a.do("GET", "/api/templates", ""), http.StatusConflict)
}

func TestTemplateBuiltOnTheAdministratorsSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	release := make(chan struct{})
	var gotBuilder templates.Builder
	var gotTemplate templates.Template
	var gotTicket *pve.Ticket
	h.server.MakeTemplate = func(_ context.Context, ticket *pve.Ticket, b templates.Builder, tpl *templates.Template) (int, error) {
		gotBuilder, gotTemplate, gotTicket = b, *tpl, ticket
		b.Log("Downloading %s", "the image")
		<-release
		return 9010, nil
	}
	a := h.browser()
	a.signIn("admin@pve")
	body := `{"distribution":"kubeadm","kubernetesVersion":"v1.37.1","nodeOS":"rocky-10","node":"pve1","storage":"ceph","importStorage":"local"}`
	expect(t, a.do("POST", "/api/templates", body), http.StatusAccepted)
	// One job at a time, of any kind.
	expect(t, a.do("POST", "/api/templates", body), http.StatusConflict)
	close(release)
	job := templateBuildEnded(h.server.Appliance)
	if job.State != "succeeded" || !slices.Contains(job.Log, "Downloading the image") || !strings.Contains(strings.Join(job.Log, "\n"), "is VM 9010") {
		t.Fatalf("job = %+v", job)
	}
	if _, built := templates.BuildOf(gotTemplate.Tags); !built || gotTemplate.LineName != "kubehenge-kubeadm-v1.37.1-rocky-10" ||
		!strings.HasPrefix(gotTemplate.Name, gotTemplate.LineName+"-build-") || gotBuilder.Pool != templatePool || gotBuilder.Node != "pve1" ||
		gotBuilder.Storage != "ceph" {
		t.Fatalf("built %+v with %+v", gotTemplate, gotBuilder)
	}
	if gotTicket == nil || gotTicket.Username != "admin@pve" || h.accounts.renewals == 0 {
		t.Fatalf("ticket %+v after %d renewals", gotTicket, h.accounts.renewals)
	}
	// The setup's own record stays about the management cluster.
	if h.server.Appliance.Current() != nil {
		t.Fatal("the template build shows as a run of the management cluster")
	}
}

func TestFinishedTemplateBuildIsListed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	release := make(chan struct{})
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		<-release
		h.accounts.mu.Lock()
		defer h.accounts.mu.Unlock()
		h.accounts.members = append(h.accounts.members, pve.Member{
			VMID: 9010, Node: "pve1", Type: "qemu", Name: "kubehenge-kubeadm-v1.37.1-almalinux-10",
			Template: 1, Tags: "kubeadm-v1.37.1-almalinux-10;kubehenge",
		})
		return 9010, nil
	}
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/templates", `{"distribution":"kubeadm","kubernetesVersion":"v1.37.1","node":"pve1","storage":"ceph","importStorage":"local"}`),
		http.StatusAccepted)
	// The build ends while the templates are being listed.
	h.accounts.mu.Lock()
	h.accounts.listed = func() {
		h.accounts.mu.Lock()
		h.accounts.listed = nil
		h.accounts.mu.Unlock()
		close(release)
		templateBuildEnded(h.server.Appliance)
	}
	h.accounts.mu.Unlock()
	listed := func() templatesView {
		t.Helper()
		rec := a.do("GET", "/api/templates", "")
		expect(t, rec, http.StatusOK)
		var got templatesView
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for range 2 {
		got := listed()
		built := slices.ContainsFunc(got.Templates, func(v templateView) bool { return v.VMID == 9010 })
		if got.Job.State == "succeeded" && !built {
			t.Fatalf("the build shows as finished, but its template is not listed: %+v", got)
		}
		if built && got.Job.State != "succeeded" {
			t.Fatalf("template 9010 listed beside job %+v", got.Job)
		}
	}
	if got := listed(); got.Job.State != "succeeded" || len(got.Templates) != 4 {
		t.Fatalf("after the build: %+v", got)
	}
}

func TestTemplateRequestsAreChecked(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"distribution": `{"distribution":"flatcar","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"talos":        `{"distribution":"talos","talosVersion":"1.14","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"version":      `{"distribution":"kubeadm","kubernetesVersion":"1.37","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"node":         `{"distribution":"rke2","node":"","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"node OS":      `{"distribution":"rke2","nodeOS":"leap-16.1","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"node OS name": `{"distribution":"rke2","nodeOS":"almalinux","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"network":      `{"distribution":"rke2","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0"}`,
		"gateway":      `{"distribution":"talos","talosVersion":"v1.14.4","node":"pve1","storage":"ceph","importStorage":"local","bridge":"vmbr0","buildAddress":"192.0.2.50/24","buildGateway":"198.51.100.1","buildDNS":["192.0.2.1"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			withTemplates(t, h)
			h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
				t.Error("a refused request was built")
				return 0, nil
			}
			a := h.browser()
			a.signIn("admin@pve")
			expect(t, a.do("POST", "/api/templates", body), http.StatusUnprocessableEntity)
		})
	}
}

func TestTemplateBuildRefusesAVLANOnAVLANZone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		t.Error("a refused request was built")
		return 0, nil
	}
	a := h.browser()
	a.signIn("admin@pve")
	body := `{"distribution":"talos","talosVersion":"v1.14.4","node":"pve1","storage":"ceph","importStorage":"local","bridge":"corp","vlan":30}`
	rec := a.do("POST", "/api/templates", body)
	expect(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "VNet corp is in a VLAN zone and tags already") {
		t.Errorf("answer = %s", rec.Body)
	}
}

func TestFailedTemplateBuildReported(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		return 0, errors.New("no storage local on node pve1")
	}
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/templates", `{"distribution":"rke2","node":"pve1","storage":"ceph","importStorage":"local"}`), http.StatusAccepted)
	if job := templateBuildEnded(h.server.Appliance); job.State != "failed" || !strings.HasSuffix(job.Error, ": no storage local on node pve1") {
		t.Fatalf("job = %+v", job)
	}
}

func TestTemplateInUseIsKept(t *testing.T) {
	t.Parallel()
	kubeadm := cluster("default", "two")
	kubeadm.Spec.Topology.ClassRef.Name = "kubehenge-kubeadm"
	kubeadm.Spec.Topology.Version = "v1.37.1"
	// Mid-upgrade: a machine still runs the version before.
	old := &clusterv1.Machine{}
	old.Namespace, old.Name = "default", "two-old"
	old.Labels = map[string]string{clusterv1.ClusterNameLabel: "two"}
	old.Spec.ClusterName, old.Spec.Version = "two", "v1.36.5"
	h := newHarness(t, cluster("default", "one"), kubeadm, old)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) { return 0, nil }
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("DELETE", "/api/templates/9001", "")
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "default/one") {
		t.Fatalf("refusal = %s", rec.Body)
	}
	// A build no cluster's node image time picks can go.
	expect(t, a.do("DELETE", "/api/templates/9004", ""), http.StatusNoContent)
	expect(t, a.do("DELETE", "/api/templates/9002", ""), http.StatusConflict)
	expect(t, a.do("DELETE", "/api/templates/9003", ""), http.StatusNotFound)
	expect(t, a.do("DELETE", "/api/templates/42", ""), http.StatusNotFound)

	if err := h.kube.Delete(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	expect(t, a.do("DELETE", "/api/templates/9002", ""), http.StatusNoContent)
	if !slices.Equal(h.accounts.deleted, []int{9004, 9002}) {
		t.Fatalf("deleted %v", h.accounts.deleted)
	}
}

// A template build cannot start while a job holds the appliance, which the listing says before the
// form is filled in, with the same words for every action that waits for the job.
func TestTemplatesListNoActionBlockedUntilAJobHoldsTheAppliance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	release := make(chan struct{})
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		<-release
		return 9010, nil
	}
	a := h.browser()
	a.signIn("admin@pve")
	blocked := func() map[string]block {
		t.Helper()
		rec := a.do("GET", "/api/templates", "")
		expect(t, rec, http.StatusOK)
		var got templatesView
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.Blocked
	}
	if got := blocked(); len(got) != 0 {
		t.Fatalf("blocked while idle = %v", got)
	}
	expect(t, a.do("POST", "/api/templates", `{"distribution":"kubeadm","kubernetesVersion":"v1.37.1","node":"pve1","storage":"ceph","importStorage":"local"}`),
		http.StatusAccepted)
	got := blocked()
	for _, action := range []string{actionTemplate, actionApply, actionRemove, actionManagementUpgrade, actionApplianceUpgrade, actionManagementSnapshot, actionManagementRestore} {
		if want := (block{Why: "Template build under way", Link: "/runs/template"}); got[action] != want {
			t.Errorf("%s = %v, want %v", action, got[action], want)
		}
	}
	close(release)
	templateBuildEnded(h.server.Appliance)
	if got := blocked(); len(got) != 0 {
		t.Errorf("blocked after the build = %v", got)
	}
}

func TestClusterBeingDeletedBlocksItsActions(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{}
	// A cluster without backups cannot be backed up or restored, and nothing else waits.
	if got := clusterBlocks(c, time.Now()); len(got) != 3 || got[actionBackUp].Why != backupsOff {
		t.Fatalf("blocked = %v", got)
	}
	now := metav1.Now()
	c.DeletionTimestamp = &now
	got := clusterBlocks(c, time.Now())
	for _, action := range []string{actionScale, actionUpgrade, actionPause, actionResume, actionDelete} {
		if got[action].Why != "Being deleted" {
			t.Errorf("%s = %v", action, got[action])
		}
	}
}

// A class with no VM template on any node OS it offers cannot make a cluster yet, which the create
// form says before it is filled in.
func TestNoUsableTemplateBlocksCreate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		view classView
		want bool
	}{
		"template on the class":      {classView{}, false},
		"no template on the class":   {classView{NoTemplate: "none"}, true},
		"one node OS has a template": {classView{NodeOSes: []nodeOSChoice{{NoTemplate: "none"}, {}}}, false},
		"no node OS has a template":  {classView{NodeOSes: []nodeOSChoice{{NoTemplate: "none"}}}, true},
	} {
		if got := noUsableTemplate(&tc.view) != ""; got != tc.want {
			t.Errorf("%s: blocked = %v, want %v", name, got, tc.want)
		}
	}
}

// While a cluster rolls out an upgrade or a change, the actions that would pile on it are off with the
// run in the way named and linked, and the write handlers refuse them the same way. Pausing stays.
func TestClusterBeingUpgradedBlocksItsActions(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	c.Status.Conditions = []metav1.Condition{{
		Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionFalse,
		Reason: clusterv1.ClusterTopologyReconciledClusterUpgradingReason,
	}}
	got := clusterBlocks(c, time.Now())
	for _, action := range changeActions {
		if action == actionBackUp || action == actionRestore {
			continue // Off for want of backups as well, which says so first.
		}
		if got[action].Why != "Upgrading to "+c.Spec.Topology.Version {
			t.Errorf("%s = %v", action, got[action])
		}
	}
	if _, ok := got[actionPause]; ok {
		t.Errorf("pause = %v, want it free", got[actionPause])
	}
	h := newHarness(t, c)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"controlPlaneReplicas":3}`), http.StatusConflict)
	expect(t, b.do("PATCH", "/api/clusters/default/one", `{"paused":true}`), http.StatusOK)
	expect(t, b.do("POST", "/api/clusters/default/one/addon-changes", ""), http.StatusConflict)
}

// An upgrade whose machines have stalled waits for someone to act on the cluster, so it blocks nothing,
// while the same upgrade not yet stalled still does.
func TestStalledUpgradeBlocksNothing(t *testing.T) {
	t.Parallel()
	upgrading := func(name string, stall bool) *clusterv1.Cluster {
		c := cluster("default", name)
		c.Status.Conditions = []metav1.Condition{{
			Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionFalse,
			Reason: clusterv1.ClusterTopologyReconciledClusterUpgradingReason,
		}}
		if stall {
			c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{
				Type: provisioner.MachinesStalledCondition, Status: metav1.ConditionTrue, Reason: "Stalled", Message: "VM template not found",
			})
		}
		return c
	}
	worker := func(cluster, name string) *clusterv1.Machine {
		m := clusterMachine(cluster, name)
		m.Labels = map[string]string{clusterv1.ClusterNameLabel: cluster, clusterv1.ClusterTopologyMachineDeploymentNameLabel: "md-0"}
		return m
	}
	stuck, moving := upgrading("stuck", true), upgrading("moving", false)
	if got := clusterBlocks(stuck, time.Now()); got[actionDelete].Why != "" || got[actionOptions].Why != "" {
		t.Errorf("stalled upgrade blocks %v", got)
	}
	if got := clusterBlocks(moving, time.Now()); got[actionDelete].Why == "" {
		t.Error("an upgrade that has not stalled blocks nothing")
	}
	h := newHarness(t, stuck, moving, worker("stuck", "stuck-w-1"), worker("moving", "moving-w-1"))
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("DELETE", "/api/clusters/default/moving/machines/moving-w-1", ""), http.StatusConflict)
	expect(t, b.do("PUT", "/api/clusters/default/moving/machines/moving-w-1/replacement", ""), http.StatusConflict)
	expect(t, b.do("PUT", "/api/clusters/default/stuck/machines/stuck-w-1/replacement", ""), http.StatusNoContent)
	expect(t, b.do("DELETE", "/api/clusters/default/stuck/machines/stuck-w-1", ""), http.StatusNoContent)
}

// A management cluster upgrade or apply keeps a cluster from being created, and a template from
// being built, with the run's name and page as the reason.
func TestManagementRunNamesItselfAsTheReason(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run  runView
		want string
	}{
		"upgrade": {runView{ID: "management-cluster", Kind: runManagement, State: runRunning}, "Upgrading management cluster"},
		"apply":   {runView{ID: "management-cluster", Kind: runManagement, State: runRunning, By: "admin@pve"}, "Applying management cluster"},
		"restore": {runView{ID: "management-cluster", Kind: runManagement, State: runRunning, Action: runEtcdRestore}, "Restoring management cluster etcd"},
	} {
		got := holdingRun(&tc.run)
		if got.Why != tc.want || got.Link != "/runs/management-cluster" {
			t.Errorf("%s = %v, want %q", name, got, tc.want)
		}
	}
}

func TestCreateWaitsForAReachableNode(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.accounts.nodes = []pve.Node{{Node: "pve1", Online: false}}
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do("POST", "/api/clusters", `{"name":"web"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "No Proxmox VE node reachable") {
		t.Fatalf("refusal = %s", rec.Body)
	}
}

// notAnswering makes the harness's management cluster refuse every read, as one that is down does.
func notAnswering(t *testing.T, h *harness) {
	t.Helper()
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness's client does not watch")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("dial tcp 192.0.2.20:6443: connect: connection refused")
		},
	}))
}

// A management cluster that does not answer keeps a cluster from being created, from the wizard or
// from a spec, with the reason the create form shows.
func TestCreateWaitsForTheManagementClusterToAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	notAnswering(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	for path, body := range map[string]string{
		"/api/clusters":      `{"name":"web"}`,
		"/api/cluster-specs": `{"spec":"name: web"}`,
	} {
		rec := b.do("POST", path, body)
		expect(t, rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), "Management cluster not answering") {
			t.Fatalf("%s refusal = %s", path, rec.Body)
		}
	}
}

// What starts work on the management cluster, a template build or a rollout, is refused while it
// does not answer.
func TestTemplateWorkWaitsForTheManagementClusterToAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	notAnswering(t, h)
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/template-builds", `{"distribution":"k3s"}`), http.StatusConflict)
	expect(t, a.do("POST", "/api/templates/9004/rollout", ""), http.StatusConflict)
}

func TestTemplateBuildSucceedsWhenOfferingItFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withTemplates(t, h)
	h.server.MakeTemplate = func(context.Context, *pve.Ticket, templates.Builder, *templates.Template) (int, error) {
		return 9010, nil
	}
	var mu sync.Mutex
	offers := 0
	h.server.OfferTemplates = func(context.Context, client.Client, *pve.Ticket) error {
		mu.Lock()
		defer mu.Unlock()
		offers++
		return errors.New("the API said no")
	}
	a := h.browser()
	a.signIn("admin@pve")
	body := `{"distribution":"kubeadm","kubernetesVersion":"v1.37.1","nodeOS":"rocky-10","node":"pve1","storage":"ceph","importStorage":"local"}`
	expect(t, a.do("POST", "/api/templates", body), http.StatusAccepted)
	job := templateBuildEnded(h.server.Appliance)
	mu.Lock()
	defer mu.Unlock()
	if job.State != "succeeded" || offers != 1 {
		t.Fatalf("job %+v after %d offers", job, offers)
	}
}
