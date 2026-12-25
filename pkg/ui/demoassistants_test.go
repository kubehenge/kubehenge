package ui

import (
	"net/http"
	"slices"
	"testing"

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
	var states []assist.RequestState
	byAction := map[string]requestView{}
	for i := range got {
		states = append(states, got[i].State)
		byAction[got[i].Action] = got[i]
	}
	want := []assist.RequestState{
		assist.Waiting, assist.Waiting, assist.Waiting, assist.Waiting,
		assist.Unknown, assist.Refused, assist.Failed, assist.Done, assist.Expired,
	}
	if !slices.Equal(states, want) {
		t.Fatalf("states %v, want %v", states, want)
	}
	if q := byAction["delete_cluster"]; q.Confirm != demoLegacy || !q.Fresh {
		t.Errorf("the deletion %+v", q)
	}
	if q := byAction["change_management_cluster"]; !q.NeedsSecret {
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
	if consent.Client != demoConsentName || consent.Redirect != "127.0.0.1:33418" {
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

func TestDemoChangesNoAssistant(t *testing.T) {
	t.Parallel()
	_, b := demoAssistantsBrowser(t)
	waiting := "/api/assistants/requests/" + demoRequestList(t, b)[0].ID
	for _, path := range []string{
		waiting + "/approve", waiting + "/refuse", "/api/assistants/stop", "/api/assistants",
		"/api/assistants/consent/" + demoConsentID,
	} {
		expect(t, b.do("POST", path, "{}"), http.StatusForbidden)
	}
}
