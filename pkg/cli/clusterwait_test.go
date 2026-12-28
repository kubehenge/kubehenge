package cli

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// waitAPI answers the cluster web with the next of its states on each read, the last again and
// again, and a 503 for the first down reads.
type waitAPI struct {
	mu     sync.Mutex
	states []string
	down   int
	reads  int
	// gone is how many list reads still hold the cluster.
	gone int
	// held is what those list reads hold, clusterReady unless set.
	held string
}

const (
	clusterBuilding = `{"namespace":"clusters","name":"web","version":"v1.35.1","phase":"Provisioning","available":false,"controlPlane":{"desired":1,"ready":0},"workers":{"desired":0}}`
	clusterReady    = `{"namespace":"clusters","name":"web","version":"v1.35.1","phase":"Provisioned","available":true,"controlPlane":{"desired":1,"ready":1,"available":1,"upToDate":1},"workers":{"desired":0},"machines":[{"name":"web-cp-0","version":"v1.35.1","phase":"Running","ready":true}]}`
	clusterOld      = `{"namespace":"clusters","name":"web","version":"v1.35.1","phase":"Provisioned","available":true,"controlPlane":{"desired":1,"ready":1,"available":1,"upToDate":1},"workers":{"desired":0},"machines":[{"name":"web-cp-0","version":"v1.34.1","phase":"Running","ready":true}]}`
	clusterRetrying = `{"namespace":"clusters","name":"web","version":"v1.35.1","phase":"Provisioning","controllerError":"no room on pve1"}`
	clusterAbsent   = "absent"
	clusterFailed   = `{"namespace":"clusters","name":"web","version":"v1.35.1","phase":"Failed","conditions":[{"type":"Ready","status":"False","reason":"x","message":"no room on pve1"}]}`
)

func (a *waitAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Header.Get("Authorization") != "PVEAPIToken=dev@pve!ci=secret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/clusters/clusters/web":
		a.reads++
		if a.down > 0 {
			a.down--
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"error":"restarting"}`)
			return
		}
		if state := a.states[min(a.reads-1, len(a.states)-1)]; state != clusterAbsent {
			_, _ = fmt.Fprint(w, state)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"error":"cluster not found"}`)
	case "GET /api/clusters":
		a.reads++
		if a.gone > 0 {
			a.gone--
			_, _ = fmt.Fprint(w, `[`+cmp.Or(a.held, clusterReady)+`]`)
			return
		}
		_, _ = fmt.Fprint(w, `[]`)
	case "PATCH /api/clusters/clusters/web", "DELETE /api/clusters/clusters/web":
		_, _ = fmt.Fprint(w, `{}`)
	default:
		http.NotFound(w, r)
	}
}

func runWait(t *testing.T, api *waitAPI, args ...string) (string, string, error) {
	t.Helper()
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return runClusterWaiting(t, newClusterCommand(), srv.URL, "dev@pve!ci=secret", args...)
}

func TestClusterWaitReadyEndsWhenTheClusterIsReady(t *testing.T) {
	t.Parallel()
	_, errOut, err := runWait(t, &waitAPI{states: []string{clusterBuilding, clusterReady}}, "wait", "web", "--for", "ready", "-n", "clusters")
	if err != nil || !strings.Contains(errOut, "cluster web:") {
		t.Errorf("wait = %q, %v", errOut, err)
	}
}

func TestClusterChangeWaitsForTheClusterToBeReady(t *testing.T) {
	t.Parallel()
	api := &waitAPI{states: []string{clusterBuilding, clusterReady}}
	out, _, err := runWait(t, api, "scale", "web", "--workers", "md-0=0", "-n", "clusters")
	if err != nil || out != "cluster web changed\n" || api.reads < 3 {
		t.Errorf("change = %q, %v after %d reads", out, err, api.reads)
	}
}

func TestClusterWaitFailsWithTheReasonOfAFailedCluster(t *testing.T) {
	t.Parallel()
	_, _, err := runWait(t, &waitAPI{states: []string{clusterFailed}}, "wait", "web", "--for", "ready", "-n", "clusters")
	if err == nil || !strings.Contains(err.Error(), "no room on pve1") {
		t.Errorf("wait = %v, want the reason", err)
	}
}

func TestClusterWaitStopsAtTheTimeout(t *testing.T) {
	t.Parallel()
	_, _, err := runWait(t, &waitAPI{states: []string{clusterBuilding}}, "wait", "web", "--for", "ready", "--timeout", "1ms", "-n", "clusters")
	if err == nil || !strings.Contains(err.Error(), "which goes on in the controller") || !strings.Contains(err.Error(), "did not end within 1ms") {
		t.Errorf("wait = %v, want it to say the change goes on", err)
	}
}

func TestClusterChangeNoWaitReturnsAtOnce(t *testing.T) {
	t.Parallel()
	api := &waitAPI{states: []string{clusterBuilding}}
	_, errOut, err := runWait(t, api, "scale", "web", "--workers", "md-0=0", "--no-wait", "-n", "clusters")
	if err != nil || errOut != "" {
		t.Errorf("change --no-wait = %q, %v", errOut, err)
	}
}

func TestClusterWaitRidesOutAnOutage(t *testing.T) {
	t.Parallel()
	api := &waitAPI{states: []string{clusterReady}, down: 2}
	if _, _, err := runWait(t, api, "wait", "web", "--for", "ready", "-n", "clusters"); err != nil {
		t.Errorf("wait = %v, want the failed reads ridden out", err)
	}
}

func TestClusterWaitUpgradedWantsEveryMachineOnTheVersion(t *testing.T) {
	t.Parallel()
	_, _, err := runWait(t, &waitAPI{states: []string{clusterOld, clusterOld, clusterReady}}, "wait", "web", "--for", "upgraded", "-n", "clusters")
	if err != nil {
		t.Errorf("wait = %v", err)
	}
	_, _, err = runWait(t, &waitAPI{states: []string{clusterOld}}, "wait", "web", "--for", "upgraded", "--timeout", "1ms", "-n", "clusters")
	if err == nil || !strings.Contains(err.Error(), "did not end within") {
		t.Errorf("wait on old machines = %v, want a timeout", err)
	}
}

func TestClusterDeleteWaitsUntilTheClusterIsGone(t *testing.T) {
	t.Parallel()
	api := &waitAPI{states: []string{clusterReady}, gone: 1}
	out, errOut, err := runWait(t, api, "delete", "web", "--yes", "-n", "clusters")
	if err != nil || !strings.Contains(out, "deleting") || !strings.Contains(errOut, "gone") {
		t.Errorf("delete = %q, %q, %v", out, errOut, err)
	}
}

func TestClusterWaitDeletedSaysThatAPausedClusterWaits(t *testing.T) {
	t.Parallel()
	paused := `{"namespace":"clusters","name":"web","phase":"Deleting","deleting":true,"deletion":{"waiting":[{"kind":"Cluster","name":"web","reason":"the cluster is paused, so nothing is deleted"}]}}`
	_, errOut, err := runWait(t, &waitAPI{states: []string{paused}, held: paused, gone: 1}, "wait", "web", "--for", "deleted", "-n", "clusters")
	if err != nil || !strings.Contains(errOut, "cluster web: Deleting, paused\n") || !strings.Contains(errOut, "so nothing is deleted") {
		t.Errorf("wait = %q, %v", errOut, err)
	}
}

func TestClusterWaitNeedsWhatToWaitFor(t *testing.T) {
	t.Parallel()
	if _, _, err := runWait(t, &waitAPI{states: []string{clusterReady}}, "wait", "web"); err == nil || !strings.Contains(err.Error(), "--for") {
		t.Errorf("wait without --for = %v", err)
	}
}

func TestClusterWaitKeepsWaitingThroughATransientError(t *testing.T) {
	t.Parallel()
	_, errOut, err := runWait(t, &waitAPI{states: []string{clusterRetrying, clusterReady}}, "wait", "web", "--for", "ready", "-n", "clusters")
	if err != nil || strings.Count(errOut, "no room on pve1") != 1 {
		t.Errorf("wait = %q, %v, want the error shown once and a success", errOut, err)
	}
}

func TestClusterWaitNamesTheLastErrorAtTheTimeout(t *testing.T) {
	t.Parallel()
	_, _, err := runWait(t, &waitAPI{states: []string{clusterRetrying}}, "wait", "web", "--for", "ready", "--timeout", "3s", "-n", "clusters")
	if err == nil || !strings.Contains(err.Error(), "did not end within") || !strings.Contains(err.Error(), "no room on pve1") {
		t.Errorf("wait = %v, want a timeout naming the error", err)
	}
}

func TestClusterWaitEndsAtOnceOnAClusterNotFound(t *testing.T) {
	t.Parallel()
	_, _, err := runWait(t, &waitAPI{states: []string{clusterAbsent}}, "wait", "web", "--for", "ready", "-n", "clusters")
	if err == nil || err.Error() != "cluster web not found" {
		t.Errorf("wait = %v, want not found", err)
	}
}

func TestClusterWaitDeletedEndsOnANotFound(t *testing.T) {
	t.Parallel()
	_, errOut, err := runWait(t, &waitAPI{states: []string{clusterAbsent}, gone: 1}, "wait", "web", "--for", "deleted", "-n", "clusters")
	if err != nil || !strings.Contains(errOut, "gone") {
		t.Errorf("wait = %q, %v", errOut, err)
	}
}
