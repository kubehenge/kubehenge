package ui

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func previewUser(t *testing.T, h *harness, name string) user {
	t.Helper()
	ns, err := h.server.namespaces(t.Context(), h.kube)
	if err != nil {
		t.Fatal(err)
	}
	return user{ticket: &pve.Ticket{Username: name}, kube: h.kube, namespaces: ns}
}

func previewMachine(name, role string) *clusterv1.Machine {
	m := clusterMachine("one", name)
	if role == workerRole {
		delete(m.Labels, clusterv1.MachineControlPlaneLabel)
		m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel] = "md-0"
	}
	return m
}

func previewHarness(t *testing.T, change func(*clusterv1.Cluster)) (*harness, client.ObjectKey) {
	t.Helper()
	objects := backingUp(time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC))
	c, ok := objects[0].(*clusterv1.Cluster)
	if !ok {
		t.Fatal("the first object is not the cluster")
	}
	c.UID = "uid-one"
	settled(c, time.Date(2026, 10, 13, 8, 0, 0, 0, time.UTC))
	if change != nil {
		change(c)
	}
	health, ok := objects[1].DeepCopyObject().(*corev1.Secret)
	if !ok {
		t.Fatal("the second object is not a secret")
	}
	health.Name, health.ResourceVersion = provisioner.IdentitySecretName("one", provisioner.IdentityHealth), ""
	objects = append(objects, health,
		previewMachine("one-cp-1", controlPlaneRole), previewMachine("one-w-1", workerRole), previewMachine("one-w-2", workerRole))
	h := newHarness(t, append(objects, machineHealthCheckOf(c))...)
	held := veleroObjects()
	for _, o := range held {
		if u, ok := o.(*unstructured.Unstructured); ok {
			u.SetResourceVersion("3")
		}
	}
	v := newVelero(t, h, held...)
	v.settled(t)
	claims := kubefake.NewClientset(&corev1.PersistentVolumeClaim{Namespace: "shop", Name: "data", ResourceVersion: "7"})
	h.server.ConnectWorkload = func(string, []byte, string) (*Workload, error) {
		return &Workload{Kube: claims, Dynamic: v.client}, nil
	}
	return h, client.ObjectKeyFromObject(c)
}

func stops(p *preview) []string {
	var out []string
	for _, w := range p.Warnings {
		if w.Stops {
			out = append(out, w.Code)
		}
	}
	return out
}

func has(items []previewItem, kind, name string) bool {
	return slices.Contains(items, previewItem{Kind: kind, Name: name})
}

func mustPreview(t *testing.T) func(*preview, *previewRefusal) *preview {
	t.Helper()
	return func(p *preview, no *previewRefusal) *preview {
		t.Helper()
		if no != nil {
			t.Fatalf("refused %d: %s", no.Status, no.Message)
		}
		return p
	}
}

func versions(t *testing.T, h *harness) []string {
	t.Helper()
	var clusters clusterv1.ClusterList
	var machines clusterv1.MachineList
	var secrets corev1.SecretList
	var configs corev1.ConfigMapList
	for _, list := range []client.ObjectList{&clusters, &machines, &secrets, &configs} {
		if err := h.kube.List(t.Context(), list); err != nil {
			t.Fatal(err)
		}
	}
	out := make([]string, 0, len(clusters.Items)+len(machines.Items)+len(secrets.Items)+len(configs.Items))
	for i := range clusters.Items {
		out = append(out, clusters.Items[i].Name+" "+clusters.Items[i].ResourceVersion)
	}
	for i := range machines.Items {
		out = append(out, machines.Items[i].Name+" "+machines.Items[i].ResourceVersion)
	}
	for i := range secrets.Items {
		out = append(out, secrets.Items[i].Name+" "+secrets.Items[i].ResourceVersion)
	}
	for i := range configs.Items {
		out = append(out, configs.Items[i].Name+" "+configs.Items[i].ResourceVersion)
	}
	return out
}

func TestPreviewOfDeletingAClusterLosesVolumeSnapshotsWhateverTheSettings(t *testing.T) {
	t.Parallel()
	h, _ := onTheVolume(t)
	c := h.cluster()
	settled(c, time.Date(2026, 10, 13, 8, 0, 0, 0, time.UTC))
	for i := range c.Spec.Topology.Variables {
		if c.Spec.Topology.Variables[i].Name == "etcdSnapshots" {
			c.Spec.Topology.Variables[i].Value.Raw = []byte(`{"enabled":false}`)
		}
	}
	if err := h.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	u := previewUser(t, h.harness, "admin@pve")
	p := mustPreview(t)(h.server.previewDeleteCluster(t.Context(), u, client.ObjectKeyFromObject(c), &confirmRequest{DeleteEtcdSnapshots: true}))
	if !has(p.Lost, "Snapshot", h.name) || has(p.Kept, "Snapshot", h.name) {
		t.Errorf("kept %+v, lost %+v", p.Kept, p.Lost)
	}
}

func TestPreviewOfDeletingAClusterListsWhatGoesAndWhatStays(t *testing.T) {
	t.Parallel()
	h, key := previewHarness(t, nil)
	before := versions(t, h)
	p := mustPreview(t)(h.server.previewDeleteCluster(t.Context(), previewUser(t, h, "admin@pve"), key, &confirmRequest{}))
	for _, want := range [][2]string{{"Cluster", "default/one"}, {"Machine", "one-cp-1"}, {"Machine", "one-w-1"}, {"Volume", "shop/data"}} {
		if !has(p.Lost, want[0], want[1]) {
			t.Errorf("%v is not lost: %+v", want, p.Lost)
		}
	}
	if !has(p.Kept, "Backup", "kept") || has(p.Lost, "Backup", "kept") {
		t.Errorf("the backup should stay: kept %+v, lost %+v", p.Kept, p.Lost)
	}
	if slices.Contains(stops(p), warnEveryWorker) {
		t.Errorf("deleting a cluster carries %v", stops(p))
	}
	for _, o := range p.Read {
		if o.Kind == "" || o.Name == "" || o.ResourceVersion == "" {
			t.Errorf("incomplete object %+v", o)
		}
	}
	if after := versions(t, h); !slices.Equal(before, after) {
		t.Errorf("the preview changed something: %v then %v", before, after)
	}
}

func TestPreviewStopsWhenTheLastWorkerGoes(t *testing.T) {
	t.Parallel()
	h, key := previewHarness(t, nil)
	admin := previewUser(t, h, "admin@pve")
	p := mustPreview(t)(h.server.previewReplaceMachine(t.Context(), admin, key, "one-w-1"))
	if !has(p.Lost, "Machine", "one-w-1") || len(stops(p)) != 0 {
		t.Errorf("replacing one of two workers: lost %+v, stopped by %v", p.Lost, stops(p))
	}
	p = mustPreview(t)(h.server.previewRemoveMachine(t.Context(), admin, key, "one-w-1"))
	if !has(p.Lost, "Machine", "one-w-1") || len(stops(p)) != 0 {
		t.Errorf("removing one of two workers: lost %+v, stopped by %v", p.Lost, stops(p))
	}

	h, key = previewHarness(t, func(c *clusterv1.Cluster) {
		c.Spec.Topology.Workers.MachineDeployments[0].Replicas = new(int32(1))
	})
	p = mustPreview(t)(h.server.previewReplaceMachine(t.Context(), previewUser(t, h, "admin@pve"), key, "one-w-1"))
	if len(stops(p)) != 0 || !slices.Equal(notes(p), []string{warnEveryWorker}) {
		t.Errorf("replacing the only worker warns %+v", p.Warnings)
	}
}

func TestPreviewRefusesReplacingTheOnlyControlPlaneAsTheHandlerDoes(t *testing.T) {
	t.Parallel()
	h, key := previewHarness(t, nil)
	p, no := h.server.previewReplaceMachine(t.Context(), previewUser(t, h, "admin@pve"), key, "one-cp-1")
	admin := h.browser()
	admin.signIn("admin@pve")
	rec := admin.do("PUT", "/api/clusters/default/one/machines/one-cp-1/replacement", "")
	if p != nil || no == nil || no.Status != rec.Code || !strings.Contains(rec.Body.String(), no.Message) {
		t.Errorf("preview %+v refused %+v, the handler answered %d %s", p, no, rec.Code, rec.Body)
	}
}

func TestPreviewWarnsOfAnUnhealthyCluster(t *testing.T) {
	t.Parallel()
	h, key := previewHarness(t, nil)
	var check clusterv1.MachineHealthCheck
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "one-md-0"}, &check); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Delete(t.Context(), &check); err != nil {
		t.Fatal(err)
	}
	p := mustPreview(t)(h.server.previewSilence(t.Context(), previewUser(t, h, "admin@pve"), key, "", &silenceRequest{Change: false, Until: h.clock.Add(time.Hour)}))
	if slices.Contains(stops(p), warnUnhealthy) || !slices.Contains(notes(p), warnUnhealthy) {
		t.Errorf("warnings %+v", p.Warnings)
	}
}

func TestPreviewsAnswer(t *testing.T) {
	t.Parallel()
	h, key := previewHarness(t, nil)
	admin := previewUser(t, h, "admin@pve")
	ctx := t.Context()
	for name, preview := range map[string]func() (*preview, *previewRefusal){
		"delete backup": func() (*preview, *previewRefusal) { return h.server.previewDeleteBackup(ctx, admin, key, "kept") },
		"back up":       func() (*preview, *previewRefusal) { return h.server.previewBackUp(ctx, admin, key) },
		"restore backup": func() (*preview, *previewRefusal) {
			return h.server.previewRestoreBackup(ctx, admin, key, &restoreRequest{Backup: "kept"})
		},
		"addon changes": func() (*preview, *previewRefusal) { return h.server.previewAddonChanges(ctx, admin, key) },
	} {
		p, no := preview()
		if no != nil {
			t.Errorf("%s refused %d: %s", name, no.Status, no.Message)
		} else if len(p.Read) == 0 || len(p.Touched) == 0 && name != "addon changes" {
			t.Errorf("%s read %+v and touched %+v", name, p.Read, p.Touched)
		}
	}
}

func TestEveryPreviewRefusesWithoutRightsAndNamesNothing(t *testing.T) {
	t.Parallel()
	h, key := previewHarness(t, nil)
	nobody := previewUser(t, h, "otp@pve")
	viewer := previewUser(t, h, "viewer@pve")
	ctx := t.Context()
	s := h.server
	for _, u := range []user{nobody, viewer} {
		for i, preview := range previews(ctx, s, u, key) {
			p, no := preview()
			if p != nil || no == nil || no.Status < http.StatusBadRequest {
				t.Errorf("%s, preview %d: %+v, %+v", u.ticket.Username, i, p, no)
				continue
			}
			for _, secret := range []string{"one-cp-1", "one-w-1", "shop/data", "kept"} {
				if strings.Contains(no.Message, secret) {
					t.Errorf("%s, preview %d names %s: %s", u.ticket.Username, i, secret, no.Message)
				}
			}
		}
	}
}

func previews(ctx context.Context, s *Server, u user, key client.ObjectKey) []func() (*preview, *previewRefusal) {
	return []func() (*preview, *previewRefusal){
		func() (*preview, *previewRefusal) { return s.previewCordon(ctx, u, key, "one-w-1", true) },
		func() (*preview, *previewRefusal) { return s.previewSilence(ctx, u, key, "one-w-1", nil) },
		func() (*preview, *previewRefusal) { return s.previewDefrag(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewBackUp(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewEtcdSnapshot(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewRetryTalosUpgrade(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewAddonChanges(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewRemoveMachine(ctx, u, key, "one-w-1") },
		func() (*preview, *previewRefusal) { return s.previewReplaceMachine(ctx, u, key, "one-w-1") },
		func() (*preview, *previewRefusal) { return s.previewRebootMachine(ctx, u, key, "one-w-1") },
		func() (*preview, *previewRefusal) { return s.previewForgetMachine(ctx, u, key, "one-w-1") },
		func() (*preview, *previewRefusal) {
			return s.previewDeleteCluster(ctx, u, key, &confirmRequest{DeleteEtcdSnapshots: true})
		},
		func() (*preview, *previewRefusal) { return s.previewDeleteBackup(ctx, u, key, "kept") },
		func() (*preview, *previewRefusal) { return s.previewDeleteRemovedSnapshots(ctx, u, key) },
		func() (*preview, *previewRefusal) {
			return s.previewRestoreBackup(ctx, u, key, &restoreRequest{Backup: "kept"})
		},
		func() (*preview, *previewRefusal) { return s.previewRestoreEtcd(ctx, u, key, "snapshot") },
		func() (*preview, *previewRefusal) { return s.previewRecoverControlPlane(ctx, u, key, "one-cp-1") },
		func() (*preview, *previewRefusal) { return s.previewAbandonDeletion(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewRotateDeployKey(ctx, u, key) },
		func() (*preview, *previewRefusal) { return s.previewTestNotifications(ctx, u) },
		func() (*preview, *previewRefusal) { return s.previewManagementSnapshot(ctx, u) },
		func() (*preview, *previewRefusal) { return s.previewApplianceUpgrade(ctx, u, "v9.9.9") },
		func() (*preview, *previewRefusal) { return s.previewUpgradeSettings(ctx, u, UpgradeSettings{}) },
		func() (*preview, *previewRefusal) { return s.previewManagementChange(ctx, u, &appliance.Settings{}) },
		func() (*preview, *previewRefusal) { return s.previewBuildTemplate(ctx, u, &templateRequest{}) },
		func() (*preview, *previewRefusal) { return s.previewRollOut(ctx, u, 9000) },
		func() (*preview, *previewRefusal) { return s.previewDeleteTemplate(ctx, u, 9000) },
		func() (*preview, *previewRefusal) { return s.previewApplianceBackup(ctx, u) },
		func() (*preview, *previewRefusal) {
			return s.previewAddPin(ctx, u, &releasePinRequest{Version: "v1.36.6+k3s1"})
		},
		func() (*preview, *previewRefusal) { return s.previewRemovePin(ctx, u, "v1.36.6+k3s1") },
		func() (*preview, *previewRefusal) { return s.previewKeepMachine(ctx, u, key, "one-w-1") },
		func() (*preview, *previewRefusal) { return s.previewRefreshTemplates(ctx, u) },
		func() (*preview, *previewRefusal) { return s.previewStopManagementBackups(ctx, u) },
		func() (*preview, *previewRefusal) { return s.previewStopUnattended(ctx, u) },
		func() (*preview, *previewRefusal) {
			return s.previewPlugin(ctx, u, &assist.Replay{Route: "POST /api/plugins/{plugin}/unhold", Values: map[string]string{"plugin": "headlamp"}})
		},
		func() (*preview, *previewRefusal) {
			p, _, no := s.previewCreate(ctx, u, createClusterAction, []byte(createBody))
			return p, no
		},
	}
}

func TestPreviewRefusesAnObjectWithoutAVersion(t *testing.T) {
	t.Parallel()
	p := &preview{}
	p.read("Machine", previewMachine("one-w-1", workerRole))
	if got, no := p.done(); got != nil || no == nil || no.Status != http.StatusConflict {
		t.Errorf("got %+v, %+v", got, no)
	}
}

func notes(p *preview) []string {
	var out []string
	for _, w := range p.Warnings {
		if !w.Stops && w.Code != warnNoBackup {
			out = append(out, w.Code)
		}
	}
	return out
}

func TestAMovedBackupTargetIsNoted(t *testing.T) {
	t.Parallel()
	was := appliance.BackupTarget{Name: "primary", Endpoint: "https://a.example", Bucket: "b"}
	changed := func(change func(*appliance.BackupTarget)) []string {
		is := was
		change(&is)
		p := &preview{}
		weakerGuards(p, &appliance.Settings{BackupTargets: []appliance.BackupTarget{was}}, &appliance.Settings{BackupTargets: []appliance.BackupTarget{is}})
		if len(stops(p)) != 0 {
			t.Error("a note stops it", p.Warnings)
		}
		return notes(p)
	}
	for _, change := range []func(*appliance.BackupTarget){
		func(t *appliance.BackupTarget) { t.Endpoint = "https://b.example" },
		func(t *appliance.BackupTarget) { t.Bucket = "other" },
		func(t *appliance.BackupTarget) { t.Region = "other" },
		func(t *appliance.BackupTarget) { t.Prefix = "other" },
		func(t *appliance.BackupTarget) { t.CACertificate = "other" },
	} {
		if got := changed(change); !slices.Equal(got, []string{warnGuardWeaker}) {
			t.Error(got)
		}
	}
	if got := changed(func(t *appliance.BackupTarget) { t.NoChecksums = true }); len(got) != 0 {
		t.Error(got)
	}
}

func TestEveryActionWhosePreviewCanLoseIsMarked(t *testing.T) {
	t.Parallel()
	classified := []string{"change_lossy_settings", "remove_nodes", "delete_cluster", "delete_backup", "restore_etcd", "abandon_deletion"}
	reports := map[string][]string{
		"classified":                    classified,
		"accessPreview":                 {"change_access"},
		"managementChange":              {"recover_management_cluster", "remove_management_cluster"},
		"loseNewer":                     {"change_management_cluster"},
		"previewCredential":             {assist.ActionCredential},
		"certificateChange":             {"change_certificate"},
		"loseUploaded":                  {"change_certificate"},
		"replaceCertificate":            {"change_certificate"},
		"loseSaved":                     {"change_certificate"},
		"previewRemoveMachine":          {"remove_nodes"},
		"previewReplaceMachine":         {"replace_machine"},
		"previewForgetMachine":          {"forget_machine"},
		"previewDeleteCluster":          {"delete_cluster"},
		"previewVolumes":                {"delete_cluster"},
		"previewDeleteBackup":           {"delete_backup"},
		"previewDeleteRemovedSnapshots": {"delete_backup"},
		"previewRestoreEtcd":            {"restore_etcd"},
		"previewRecoverControlPlane":    {"recover_control_plane"},
		"previewAbandonDeletion":        {"abandon_deletion"},
		"previewRollOut":                {"roll_out_template"},
		"previewDeleteTemplate":         {"delete_template"},
		"previewStopManagementBackups":  {"change_lossy_settings"},
		"previewManagementChange":       {"change_management_cluster"},
		"previewManagementBackups":      {"change_management_cluster"},
		"weakerGuards":                  {"change_management_cluster"},
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && usesLose(fn) {
				found = append(found, fn.Name.Name)
			}
		}
	}
	slices.Sort(found)
	if want := slices.Sorted(maps.Keys(reports)); !slices.Equal(found, want) {
		t.Fatalf("functions that report a loss: %v, listed: %v", found, want)
	}
	for _, a := range assist.Actions {
		for fn, actions := range reports {
			if a.Switch && slices.Contains(actions, a.Name) && !canLose(&a) {
				t.Errorf("%s reports a loss, and %s is not marked canLose", fn, a.Name)
			}
		}
	}
}

func usesLose(fn *ast.FuncDecl) bool {
	uses := false
	ast.Inspect(fn, func(n ast.Node) bool {
		s, ok := n.(*ast.SelectorExpr)
		uses = uses || ok && s.Sel.Name == "lose"
		return !uses
	})
	return uses
}
