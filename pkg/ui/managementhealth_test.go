package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func managementNodeObject(name string, ready corev1.ConditionStatus, message string) *corev1.Node {
	return &corev1.Node{
		Name: name,
		Status: corev1.NodeStatus{
			NodeInfo:   corev1.NodeSystemInfo{KubeletVersion: "v1.34.1"},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready, Message: message}},
		},
	}
}

func managementDeployment(namespace, name string, wanted, ready int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		Namespace: namespace,
		Name:      name,
		Spec:      appsv1.DeploymentSpec{Replicas: new(wanted)},
		Status:    appsv1.DeploymentStatus{ReadyReplicas: ready},
	}
}

func readHealth(t *testing.T, h *harness, user string, status int) managementHealthView {
	t.Helper()
	b := h.browser()
	b.signIn(user)
	rec := b.do("GET", "/api/setup/health", "")
	expect(t, rec, status)
	var v managementHealthView
	if status == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func TestManagementHealthListsNodesAndControllers(t *testing.T) {
	t.Parallel()
	h := newHarness(t,
		managementNodeObject("mgmt-2", corev1.ConditionFalse, "kubelet stopped posting node status"),
		managementNodeObject("mgmt-1", corev1.ConditionTrue, ""),
		managementDeployment("capmox-system", "capmox-controller-manager", 1, 0),
		managementDeployment("capi-system", "capi-controller-manager", 1, 1),
	)
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	want := managementHealthView{
		Answers: true,
		Nodes: []managementNode{
			{Name: "mgmt-1", Ready: true, Kubelet: "v1.34.1"},
			{Name: "mgmt-2", Message: "kubelet stopped posting node status", Kubelet: "v1.34.1"},
		},
		Controllers: []managementController{
			{Namespace: "capi-system", Name: "capi-controller-manager", Ready: 1, Wanted: 1},
			{Namespace: "capmox-system", Name: "capmox-controller-manager", Ready: 0, Wanted: 1},
		},
		Verdict: managementDegraded,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("health %+v, want %+v", got, want)
	}
}

func TestManagementHealthCountsAControllerOnItsFirstStartAsNoFault(t *testing.T) {
	t.Parallel()
	now := newHarness(t).server.now()
	ago := func(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }
	labels := map[string]string{"app": "store"}
	deployment := func(created, unavailable time.Duration, extra ...appsv1.DeploymentCondition) *appsv1.Deployment {
		d := managementDeployment("kubehenge-system", "kubehenge-backup-store", 1, 0)
		d.CreationTimestamp, d.Spec.Selector = ago(created), &metav1.LabelSelector{MatchLabels: labels}
		d.Status.Conditions = append(extra, appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, LastTransitionTime: ago(unavailable)})
		return d
	}
	pod := func(age time.Duration, restarts int32, ready corev1.ConditionStatus) *corev1.Pod {
		return &corev1.Pod{
			Namespace: "kubehenge-system", Name: "store-1", Labels: labels, CreationTimestamp: ago(age),
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}},
				ContainerStatuses: []corev1.ContainerStatus{{Name: "store", RestartCount: restarts}},
			},
		}
	}
	const old, young = time.Hour, time.Second
	over := func(name string, phase corev1.PodPhase) *corev1.Pod {
		p := pod(old, 0, corev1.ConditionFalse)
		p.Name, p.Status.Phase = name, phase
		return p
	}
	pastDeadline := appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded"}
	for name, tc := range map[string]struct {
		objects    []client.Object
		unreadable bool
		starting   bool
	}{
		"just scaled up, no pod yet":   {objects: []client.Object{deployment(old, young)}, starting: true},
		"just scaled up":               {objects: []client.Object{deployment(old, young), pod(young, 0, corev1.ConditionFalse)}, starting: true},
		"no pod for too long":          {objects: []client.Object{deployment(old, old)}},
		"crash loop, not ready":        {objects: []client.Object{deployment(young, young), pod(young, 3, corev1.ConditionFalse)}},
		"crash loop, ready a moment":   {objects: []client.Object{deployment(young, young), pod(young, 3, corev1.ConditionTrue)}},
		"an old pod stops being ready": {objects: []client.Object{deployment(old, young), pod(old, 0, corev1.ConditionFalse)}},
		"not schedulable for too long": {objects: []client.Object{deployment(old, old), pod(old, 0, corev1.ConditionFalse)}},
		"past its deadline":            {objects: []client.Object{deployment(young, young, pastDeadline), pod(young, 0, corev1.ConditionFalse)}},
		"beside evicted and finished pods": {objects: []client.Object{
			deployment(old, young), pod(young, 0, corev1.ConditionFalse),
			over("evicted", corev1.PodFailed), over("finished", corev1.PodSucceeded),
		}, starting: true},
		"pods unreadable": {objects: []client.Object{deployment(young, young), pod(young, 0, corev1.ConditionFalse)}, unreadable: true},
	} {
		h := newHarness(t, append(tc.objects, managementNodeObject("mgmt-1", corev1.ConditionTrue, ""))...)
		kube, ok := h.kube.(client.WithWatch)
		if !ok {
			t.Fatal("the harness's client does not watch")
		}
		if tc.unreadable {
			h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if _, pods := list.(*corev1.PodList); pods {
						return errors.New("forbidden")
					}
					return c.List(ctx, list, opts...)
				},
			}))
		}
		got := readHealth(t, h, "admin@pve", http.StatusOK)
		want := managementDegraded
		if tc.starting {
			want = managementHealthy
		}
		if len(got.Controllers) != 1 || got.Controllers[0].Starting != tc.starting || got.Verdict != want {
			t.Errorf("%s: %+v, verdict %s, want starting %t", name, got.Controllers, got.Verdict, tc.starting)
		}
		namespaces, err := h.server.namespaces(t.Context(), h.server.currentKube())
		if err != nil {
			t.Fatal(err)
		}
		found := &notifyFound{read: map[string]bool{}}
		h.server.findManagement(t.Context(), h.server.currentKube(), namespaces, found)
		notified := slices.ContainsFunc(found.problems, func(n notify.Notice) bool { return strings.HasPrefix(n.Key, "management/controller/") })
		if notified == tc.starting {
			t.Errorf("%s: notified %t, want %t", name, notified, !tc.starting)
		}
	}
}

func TestAReplacedPodLeavesTheControllersNoticeAsItIs(t *testing.T) {
	t.Parallel()
	now := newHarness(t).server.now()
	labels := map[string]string{"app": "store"}
	d := managementDeployment("kubehenge-system", "kubehenge-backup-store", 1, 0)
	d.Spec.Selector = &metav1.LabelSelector{MatchLabels: labels}
	d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now)}}
	pod := func(name string, created time.Time) *corev1.Pod {
		return &corev1.Pod{
			Namespace: "kubehenge-system", Name: name, Labels: labels, CreationTimestamp: metav1.NewTime(created),
			Status: corev1.PodStatus{Phase: corev1.PodPending},
		}
	}
	old := pod("store-1", now.Add(-time.Hour))
	h := newHarness(t, d, old)
	namespaces, err := h.server.namespaces(t.Context(), h.kube)
	if err != nil {
		t.Fatal(err)
	}
	var state notifyState
	told := func(at time.Time) []notify.Notice {
		found := &notifyFound{read: map[string]bool{}}
		h.server.findManagement(t.Context(), h.kube, namespaces, found)
		return state.step(at, found)
	}
	told(now)
	if got := told(now.Add(notifyHold)); len(got) != 1 || got[0].Severity != notify.Warning {
		t.Fatalf("told %+v, want the warning", got)
	}
	if err := h.kube.Delete(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.Create(t.Context(), pod("store-2", now)); err != nil {
		t.Fatal(err)
	}
	if got := told(now.Add(2 * notifyHold)); len(got) != 0 {
		t.Fatalf("told %+v while the replacement starts, want nothing", got)
	}
	if len(state.Problems) != 1 {
		t.Fatalf("problems %+v, want the told one kept", state.Problems)
	}
}

func TestManagementHealthShowsWhetherTheControllerReachesProxmoxVE(t *testing.T) {
	t.Parallel()
	failing := `{"ok":false,"error":"Get \"https://pve.internal:8006/api2/json/version\": dial tcp: lookup pve.internal: no such host","checked":"2026-01-02T12:00:00Z"}`
	h := newHarness(t, &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: "kubehenge-proxmox-reach",
		Data: map[string]string{"reach": failing},
	})
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	if got.Proxmox == nil || got.Proxmox.OK || !strings.Contains(got.Proxmox.Error, "lookup pve.internal: no such host") {
		t.Fatalf("health %+v, want the failed reach with its error", got.Proxmox)
	}
	if none := readHealth(t, newHarness(t), "admin@pve", http.StatusOK); none.Proxmox != nil {
		t.Fatalf("no record yet, but health says %+v", none.Proxmox)
	}
}

func TestManagementHealthSaysWhenHostMaintenanceIsNotVisible(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: "kubehenge-proxmox-reach",
		Data: map[string]string{"reach": `{"ok":true,"blind":"Sys.Audit on /","checked":"2026-01-02T12:00:00Z"}`},
	})
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	if got.Proxmox == nil || !got.Proxmox.OK || got.Proxmox.Blind != "Sys.Audit on /" {
		t.Fatalf("health %+v, want the missing privilege", got.Proxmox)
	}
}

func TestManagementHealthIsDegradedWithoutQuorum(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reachMap(`{"ok":true,"noQuorum":true,"checked":"2026-01-02T12:00:00Z"}`))
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	if got.Proxmox == nil || !got.Proxmox.NoQuorum || got.Verdict != managementDegraded {
		t.Fatalf("health %+v, verdict %q, want degraded with no quorum", got.Proxmox, got.Verdict)
	}
}

func TestManagementHealthNamesTheNodesThatDoNotAnswerForwardedCalls(t *testing.T) {
	t.Parallel()
	raw := `{"ok":true,"checked":"2026-01-02T12:00:00Z","unreachable":[{"node":"pve2","reason":"HTTP 596: certificate verify failed"}]}`
	got := readHealth(t, newHarness(t, reachMap(raw)), "admin@pve", http.StatusOK)
	want := []provisioner.NodeFault{{Node: "pve2", Reason: "HTTP 596: certificate verify failed"}}
	if got.Proxmox == nil || !reflect.DeepEqual(got.Proxmox.Unreachable, want) {
		t.Fatalf("health %+v, want %+v", got.Proxmox, want)
	}
}

const failingTokenReach = `{"ok":true,"checked":"2026-01-02T12:00:00Z","tokens":[` +
	`{"name":"Controller","ok":false,"problem":"Privileges","missing":[{"path":"/access/realm/pve","privilege":"Realm.AllocateUser"}]},` +
	`{"name":"Template builder","ok":true}]}`

func reachMap(raw string) *corev1.ConfigMap {
	return &corev1.ConfigMap{Namespace: "kubehenge-system", Name: "kubehenge-proxmox-reach", Data: map[string]string{"reach": raw}}
}

func TestManagementHealthNamesEachTokenThatFailsItsTest(t *testing.T) {
	t.Parallel()
	got := readHealth(t, newHarness(t, reachMap(failingTokenReach)), "admin@pve", http.StatusOK)
	if got.Proxmox == nil || len(got.Proxmox.Tokens) != 1 {
		t.Fatalf("health %+v, want only the failing token", got.Proxmox)
	}
	if tk := got.Proxmox.Tokens[0]; tk.Name != "Controller" || tk.Problem != "Privileges" || tk.Title != "Proxmox VE privileges missing" || !strings.Contains(tk.Message, "Realm.AllocateUser on /access/realm/pve") {
		t.Fatalf("token %+v", tk)
	}
}

func TestAnUntrustedCertificateNamesTheAppliancesNode(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reachMap(strings.Replace(failingTokenReach, `"problem":"Privileges"`, `"problem":"Certificate"`, 1)))
	h.server.ApplianceVMID, h.server.ApplianceMACs = 151, nil
	if got := readHealth(t, h, "admin@pve", http.StatusOK); got.ApplianceNode != "pve2" {
		t.Errorf("the appliance's node = %q, want pve2", got.ApplianceNode)
	}
}

func TestManagementHealthIsForThoseWhoMaySetUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	readHealth(t, h, "dev@pve", http.StatusForbidden)
}

func TestManagementHealthSaysWhenTheClusterDoesNotAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness's client does not watch")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("dial tcp 192.0.2.20:6443: connect: connection refused")
		},
	}))
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	if got.Answers || got.Error != "listing the nodes: dial tcp 192.0.2.20:6443: connect: connection refused" {
		t.Fatalf("health %+v, want the error and not answering", got)
	}
}

func TestManagementVerdictIsDegradedByAnyShortfall(t *testing.T) {
	t.Parallel()
	up := []managementNode{{Name: "a", Ready: true}}
	for name, tc := range map[string]struct {
		v    managementHealthView
		want string
	}{
		"not answering":  {managementHealthView{}, managementNotAnswering},
		"healthy":        {managementHealthView{Answers: true, Nodes: up}, managementHealthy},
		"all nodes down": {managementHealthView{Answers: true, Nodes: []managementNode{{Name: "a"}}}, managementDown},
		"a node down":    {managementHealthView{Answers: true, Nodes: append([]managementNode{{Name: "b"}}, up...)}, managementDegraded},
		"a controller":   {managementHealthView{Answers: true, Nodes: up, Controllers: []managementController{{Ready: 0, Wanted: 1}}}, managementDegraded},
		"an etcd member": {managementHealthView{Answers: true, Nodes: up, Etcd: &etcdMembersView{Healthy: 2, Members: 3}}, managementDegraded},
		"a token":        {managementHealthView{Answers: true, Nodes: up, Proxmox: &proxmoxReachView{OK: true, Tokens: []tokenProblemView{{Name: "t"}}}}, managementDegraded},
		"a backup":       {managementHealthView{Answers: true, Nodes: up, Backups: &appliance.BackupSummary{Error: "unreachable"}}, managementDegraded},
		"a spec":         {managementHealthView{Answers: true, Nodes: up, SpecsUnstored: &unstoredSpecs{}}, managementDegraded},
		"slow storage":   {managementHealthView{Answers: true, Nodes: up, SlowStorage: &slowStorageView{Share: 0.05}}, managementDegraded},
	} {
		if got := tc.v.verdictOf(); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestPinnedLeafNoteSaysSoOnlyForALeaf(t *testing.T) {
	t.Parallel()
	ca := issueSiteCert(t, "root", nil, true)
	leaf := issueSiteCert(t, "pve.internal", &ca, false)
	if got := pinnedLeafNote(leaf.pem()); !strings.Contains(got, "--proxmox-ca") {
		t.Errorf("a pinned leaf gave note %q, want the remedy", got)
	}
	for name, pem := range map[string]string{"a CA": ca.pem(), "nothing": "", "garbage": "not a certificate"} {
		if got := pinnedLeafNote(pem); got != "" {
			t.Errorf("%s gave note %q, want none", name, got)
		}
	}
}
