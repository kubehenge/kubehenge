package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

func demoAssistantsBrowser(t *testing.T) (*Server, *demoBrowser) {
	t.Helper()
	s, b := newDemo(t)
	b.signIn()
	return s, b
}

func demoRequestList(t *testing.T, b *demoBrowser) []requestView {
	t.Helper()
	var got struct {
		Requests []requestView `json:"requests"`
	}
	decodeDemo(t, b.do("GET", "/api/assistants/requests", ""), &got)
	return got.Requests
}

func TestDemoShowsItsGrants(t *testing.T) {
	t.Parallel()
	s, b := demoAssistantsBrowser(t)
	s.oauth.Tidy(t.Context())
	var got assistantsView
	decodeDemo(t, b.do("GET", "/api/assistants", ""), &got)
	if !got.Key || !got.OAuth || got.Why != "" || !got.Administrator || len(got.Grants) != 4 {
		t.Fatalf("assistants %+v", got)
	}
	ops, desk, colleague, ending := got.Grants[0], got.Grants[1], got.Grants[2], got.Grants[3]
	if ops.Name != demoOpsGrant || ops.Made != assist.ByKey || !ops.LastUse.Equal(demoAt.Add(-demoUsedAgo)) ||
		ops.Switches["upgrade_cluster"] != assist.Approval || ops.Switches["get_kubeconfig"] != assist.Off {
		t.Errorf("the key's grant %+v", ops)
	}
	if desk.Made != assist.ByOAuth || desk.Switches["get_kubeconfig"] != assist.On {
		t.Errorf("the browser's grant %+v", desk)
	}
	if colleague.Mine || colleague.Person != demoColleague {
		t.Errorf("the colleague's grant %+v", colleague)
	}
	if left := ending.Ends.Sub(demoAt); left != demoEndingLife-demoEndingAge {
		t.Errorf("the ending grant ends in %s", left)
	}
}

func TestDemoShowsItsRequests(t *testing.T) {
	t.Parallel()
	_, b := demoAssistantsBrowser(t)
	got := demoRequestList(t, b)
	states := make([]assist.RequestState, 0, len(got))
	byAction := map[string]requestView{}
	for i := range got {
		states = append(states, got[i].State)
		byAction[got[i].Action] = got[i]
	}
	want := []assist.RequestState{
		assist.Waiting, assist.Waiting, assist.Waiting, assist.Waiting,
		assist.Unknown, assist.Refused, assist.Failed, assist.Done,
	}
	if !slices.Equal(states, want) {
		t.Fatalf("states %v, want %v", states, want)
	}
	if q := byAction["delete_cluster"]; q.Confirm != demoLegacy {
		t.Errorf("the deletion %+v", q)
	}
	if q := byAction["change_management_cluster"]; !slices.Equal(q.Secrets, []string{"proxmox.token"}) {
		t.Errorf("the change that needs a secret %+v", q)
	}
	if byAction["reboot_machine"].Outcome == "" || byAction["delete_backup"].Note == "" {
		t.Errorf("finished %+v, %+v", byAction["reboot_machine"], byAction["delete_backup"])
	}
}

func TestDemoShowsItsConsentRequestAndReadOnlyCluster(t *testing.T) {
	t.Parallel()
	_, b := demoAssistantsBrowser(t)
	var consent consentView
	decodeDemo(t, b.do("GET", "/api/assistants/consent/"+demoConsentID, ""), &consent)
	if consent.Client != demoConsentName || consent.User == "" || consent.Redirect != "127.0.0.1:33418" {
		t.Errorf("consent %+v", consent)
	}
	var clusters []clusterView
	decodeDemo(t, b.do("GET", "/api/clusters", ""), &clusters)
	for i := range clusters {
		if clusters[i].AssistantsReadOnly != (clusters[i].Name == demoReadOnlyCluster) {
			t.Errorf("cluster %s read only: %v", clusters[i].Name, clusters[i].AssistantsReadOnly)
		}
	}
}

func demoWaiting(t *testing.T, b *demoBrowser, action string) string {
	t.Helper()
	list := demoRequestList(t, b)
	i := slices.IndexFunc(list, func(q requestView) bool { return q.Action == action && q.State == assist.Waiting })
	if i < 0 {
		t.Fatalf("no %s waits", action)
	}
	return "/api/assistants/requests/" + list[i].ID
}

func TestDemoApprovesAndRefusesInMemory(t *testing.T) {
	t.Parallel()
	s, b := demoAssistantsBrowser(t)
	for action, body := range map[string]string{
		"change_settings": `{}`,
		"upgrade_cluster": `{}`,
		"delete_cluster":  `{"confirm":"legacy"}`,
	} {
		var q requestView
		decodeDemo(t, b.do("POST", demoWaiting(t, b, action)+"/approve", body), &q)
		if q.State != assist.Done {
			t.Errorf("%s ended %s: %s", action, q.State, q.Outcome)
		}
	}
	web := &clusterv1.Cluster{}
	if err := s.Kube.Get(t.Context(), client.ObjectKey{Namespace: demoNamespace, Name: demoWeb}, web); err != nil {
		t.Fatal(err)
	}
	if web.Spec.Topology.Version != "v1.37.2+rke2r1" {
		t.Errorf("web runs %s after the approved upgrade", web.Spec.Topology.Version)
	}
}

func TestDemoRefusesARequest(t *testing.T) {
	t.Parallel()
	_, b := demoAssistantsBrowser(t)
	var q requestView
	decodeDemo(t, b.do("POST", demoWaiting(t, b, "change_settings")+"/refuse", `{"note":"Not now"}`), &q)
	if q.State != assist.Refused {
		t.Errorf("the request is %s", q.State)
	}
}

func TestDemoAddsAnAssistant(t *testing.T) {
	t.Parallel()
	s, b := demoAssistantsBrowser(t)
	body := fmt.Sprintf(`{"name":"Mine","switches":{},"ends":%q}`, demoAt.Add(24*time.Hour).Format(time.RFC3339))
	rec := b.do("POST", "/api/assistants", body)
	expect(t, rec, http.StatusCreated)
	var added struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if _, err := s.grants.Authenticate(t.Context(), added.Key); err != nil {
		t.Errorf("the key does not work: %v", err)
	}
}

func TestDemoTakesATestAssistant(t *testing.T) {
	t.Parallel()
	s, b := demoAssistantsBrowser(t)
	pod := "invoice-worker-" + demoSuffix("invoice-worker")
	key, err := s.AddDemoAssistant(t.Context(), fmt.Appendf(nil,
		`{"choice":"Look only","switches":{"get_kubeconfig":"on"},"logs":[{"cluster":"payments","namespace":"billing","pod":%q,"lines":["planted"]}]}`, pod))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.grants.Authenticate(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if grant.Switches["get_kubeconfig"] != assist.On || grant.Switches["delete_cluster"] != assist.Off {
		t.Errorf("switches %v", grant.Switches)
	}
	for _, q := range demoRequestList(t, b) {
		if q.State == assist.Waiting {
			t.Errorf("%s still waits", q.Action)
		}
	}
	var logs podLogView
	decodeDemo(t, b.do("GET", "/api/clusters/"+demoNamespace+"/payments/pods/billing/"+pod+"/logs?container=app", ""), &logs)
	if !slices.Equal(logs.Lines, []string{"planted"}) {
		t.Errorf("lines %q", logs.Lines)
	}
}

// The demo's clock stands still in the past, and its assistant still works over loopback.
func TestDemoServesItsTestAssistantOnLoopback(t *testing.T) {
	t.Parallel()
	s, _ := demoAssistantsBrowser(t)
	key, err := s.AddDemoAssistant(t.Context(), []byte(`{"choice":"Look only"}`))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	if text, failed := toolText(t, mcpSession(t, srv, key), "list_clusters", nil); failed {
		t.Errorf("list_clusters: %s", text)
	}
}

func TestOnlyTheDemoTakesATestAssistant(t *testing.T) {
	t.Parallel()
	if _, err := (&Server{}).AddDemoAssistant(t.Context(), []byte(`{"choice":"Look only"}`)); err == nil {
		t.Error("a server that is no demo took it")
	}
	s, _ := newDemo(t)
	if _, err := s.AddDemoAssistant(t.Context(), []byte(`{"choice":"Everything"}`)); err == nil {
		t.Error("the demo took a choice that does not exist")
	}
}
