package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const parityToken = "dev@pve!ci=secret" //nolint:gosec // the fake interface's own

// parityAPI answers the cluster web with a plan, its variables and pools, and records every request.
type parityAPI struct {
	mu    sync.Mutex
	sent  []string
	reads int
	// never keeps the boot log's ask unanswered.
	never bool
}

func (p *parityAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	p.sent = append(p.sent, r.Method+" "+r.URL.Path+" "+string(body))
	p.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /api/clusters":
		_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
	case "GET /api/clusters/clusters/web":
		_, _ = io.WriteString(w, `{"version":"v1.37.1","workerPools":[{"name":"md-0","label":"Workers"},{"name":"gpu","label":"gpu","machine":{"cores":4,"memoryMiB":8192,"diskGiB":50}}],
			"variables":{"cis":true,"workerMachine":{"cores":2,"memoryMiB":4096,"diskGiB":40},"headlamp":{"enabled":false,"hostname":"h.example"},
			"monitoring":{"enabled":true},"logs":{"enabled":true},"backups":{"enabled":true,"target":"s3","schedule":"0 1 * * *"}}}`)
	case "POST /api/clusters/clusters/web/plan":
		_, _ = io.WriteString(w, `{"changes":[{"setting":"workerPools","effect":"scales"},{"setting":"cis","effect":"all"}],"warnings":["Rolls the only control plane."]}`)
	case "POST /api/clusters/clusters/web/machines/m1/boot-log":
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"asked":true}`)
	case "GET /api/clusters/clusters/web/machines/m1/boot-log":
		p.mu.Lock()
		p.reads++
		asked := p.never || p.reads < 2
		p.mu.Unlock()
		if asked && strings.Contains(strings.Join(p.log(), "\n"), "POST") {
			_, _ = io.WriteString(w, `{"asked":true}`)
			return
		}
		_, _ = io.WriteString(w, `{"asked":false,"log":{"read":"2026-11-30T10:00:00Z","sections":[{"name":"serial","lines":["kernel up","no route"]},{"name":"agent","error":"no guest agent"}]}}`)
	default:
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{}`)
	}
}

func (p *parityAPI) log() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sent...)
}

// changes are the requests that would change something: anything but a read or the plan.
func (p *parityAPI) changes() []string {
	var out []string
	for _, s := range p.log() {
		if strings.HasPrefix(s, "GET ") || strings.Contains(s, "/plan ") {
			continue
		}
		out = append(out, s)
	}
	return out
}

func parityRun(t *testing.T, args ...string) (string, *parityAPI, error) {
	t.Helper()
	api := &parityAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	out, err := runCluster(t, srv.URL, parityToken, args...)
	return out, api, err
}

func TestClusterDryRunPrintsThePlanAndChangesNothing(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"scale", "web", "--workers", "workers=3"},
		{"pause", "web"},
		{"resume", "web"},
		{"timeouts", "web", "--control-planes", "drain=30m"},
		{"etcd", "set", "web", "--quota-gib", "4"},
		{"update", "web", "--cis"},
		{"namespace-labels", "web", "--label", "team=a"},
		{"pool", "set", "web", "gpu", "--workers", "2"},
		{"pool", "set", "web", "gpu", "--cores", "8"},
		{"pool", "delete", "web", "gpu"},
		{"upgrade", "web", "--version", "v1.37.2"},
		{"addon", "enable", "web", "istio"},
		{"addon", "disable", "web", "monitoring"},
		{"backup-schedule", "web", "--schedule", "0 3 * * *"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			out, api, err := parityRun(t, append(args, "--dry-run")...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range []string{"Plan for cluster web, nothing is changed:", "workerPools: adds or removes machines", "cis: replaces every machine, one at a time", "warning: Rolls the only control plane."} {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			if got := api.changes(); len(got) > 0 {
				t.Errorf("--dry-run sent %v", got)
			}
			if !strings.Contains(strings.Join(api.log(), "\n"), "POST /api/clusters/clusters/web/plan") {
				t.Error("the plan was not asked for")
			}
		})
	}
}

func TestClusterAddonSwitchesOneAddonAndKeepsItsSettings(t *testing.T) {
	t.Parallel()
	_, api, err := parityRun(t, "addon", "enable", "web", "headlamp")
	if err != nil {
		t.Fatal(err)
	}
	want := `PATCH /api/clusters/clusters/web {"variables":{"headlamp":{"enabled":true,"hostname":"h.example"}}}`
	if got := api.changes(); len(got) != 1 || got[0] != want {
		t.Errorf("sent %v, want %q", got, want)
	}
	_, api, err = parityRun(t, "addon", "disable", "web", "monitoring")
	if err != nil {
		t.Fatal(err)
	}
	want = `PATCH /api/clusters/clusters/web {"variables":{"logs":{"enabled":false},"monitoring":{"enabled":false}}}`
	if got := api.changes(); len(got) != 1 || got[0] != want {
		t.Errorf("sent %v, want %q", got, want)
	}
	if _, _, err = parityRun(t, "addon", "enable", "web", "nothing"); err == nil {
		t.Error("an unknown add-on was accepted")
	}
}

func TestClusterBackupScheduleKeepsTheRest(t *testing.T) {
	t.Parallel()
	_, api, err := parityRun(t, "backup-schedule", "web", "--schedule", "0 3 * * *", "--time-zone", "Europe/Zurich", "--retention-days", "14")
	if err != nil {
		t.Fatal(err)
	}
	want := `PATCH /api/clusters/clusters/web {"variables":{"backups":{"enabled":true,"retentionDays":14,"schedule":"0 3 * * *","target":"s3","timeZone":"Europe/Zurich"}}}`
	if got := api.changes(); len(got) != 1 || got[0] != want {
		t.Errorf("sent %v, want %q", got, want)
	}
	if _, _, err = parityRun(t, "backup-schedule", "web"); err == nil {
		t.Error("a schedule command with nothing to set was accepted")
	}
}

// A command changes a variable it read, so a change made to the cluster after the read is refused.
func TestClusterAddonSwitchIsRefusedWhenTheClusterChangedAfterTheRead(t *testing.T) {
	t.Parallel()
	for _, changedMeanwhile := range []bool{false, true} {
		var mu sync.Mutex
		generation, sent := 7, ""
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method + " " + r.URL.Path {
			case "GET /api/clusters/clusters/web":
				_, _ = fmt.Fprintf(w, `{"generation":%d,"variables":{"headlamp":{"enabled":false}}}`, generation)
				if changedMeanwhile {
					generation++
				}
			case "PATCH /api/clusters/clusters/web":
				sent = r.Header.Get("X-Kubehenge-Generation")
				if sent != strconv.Itoa(generation) {
					w.WriteHeader(http.StatusPreconditionFailed)
					_, _ = io.WriteString(w, `{"error":"the cluster changed meanwhile. Reload and try again"}`)
					return
				}
				_, _ = io.WriteString(w, `{}`)
			case "GET /api/clusters":
				_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
			default:
				_, _ = io.WriteString(w, `{}`)
			}
		}))
		t.Cleanup(srv.Close)
		_, err := runCluster(t, srv.URL, parityToken, "addon", "enable", "web", "headlamp")
		switch {
		case changedMeanwhile && (err == nil || !strings.Contains(err.Error(), "the cluster changed meanwhile")):
			t.Errorf("a change after the read: err = %v, want the cluster changed meanwhile", err)
		case !changedMeanwhile && (err != nil || sent != "7"):
			t.Errorf("an unchanged cluster: err = %v, generation sent %q, want 7", err, sent)
		}
	}
}

func TestClusterPoolSetSizesMachinesFromTheirCurrentSize(t *testing.T) {
	t.Parallel()
	_, api, err := parityRun(t, "pool", "set", "web", "gpu", "--cores", "8", "--memory-gib", "16")
	if err != nil {
		t.Fatal(err)
	}
	want := `PATCH /api/clusters/clusters/web {"pools":{"gpu":{"machine":{"cores":8,"diskGiB":50,"memoryMiB":16384}}}}`
	if got := api.changes(); len(got) != 1 || got[0] != want {
		t.Errorf("sent %v, want %q", got, want)
	}
	// The default pool takes the cluster's worker machine size where it has none of its own.
	_, api, err = parityRun(t, "pool", "set", "web", "Workers", "--disk-gib", "80")
	if err != nil {
		t.Fatal(err)
	}
	want = `PATCH /api/clusters/clusters/web {"pools":{"md-0":{"machine":{"cores":2,"diskGiB":80,"memoryMiB":4096}}}}`
	if got := api.changes(); len(got) != 1 || got[0] != want {
		t.Errorf("sent %v, want %q", got, want)
	}
	_, api, err = parityRun(t, "pool", "set", "web", "gpu", "--cluster-size")
	if err != nil {
		t.Fatal(err)
	}
	want = `PATCH /api/clusters/clusters/web {"pools":{"gpu":{"machine":null}}}`
	if got := api.changes(); len(got) != 1 || got[0] != want {
		t.Errorf("sent %v, want %q", got, want)
	}
	if _, _, err = parityRun(t, "pool", "set", "web", "gpu", "--cluster-size", "--cores", "2"); err == nil {
		t.Error("--cluster-size with --cores was accepted")
	}
}

func TestClusterMachineBootLog(t *testing.T) { //nolint:paralleltest // shortens bootLogPoll, which other tests read
	out, api, err := parityRun(t, "machine", "boot-log", "web", "m1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Boot log of m1, read 2026-11-30T10:00:00Z", "--- serial", "no route", "could not be read: no guest agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if got := api.changes(); len(got) > 0 {
		t.Errorf("reading the log sent %v", got)
	}
	old := bootLogPoll
	bootLogPoll = time.Millisecond
	t.Cleanup(func() { bootLogPoll = old })
	out, api, err = parityRun(t, "machine", "boot-log", "web", "m1", "--refresh")
	if err != nil || !strings.Contains(out, "no route") {
		t.Fatalf("refresh = %q, %v", out, err)
	}
	if got := api.changes(); len(got) != 1 || !strings.HasPrefix(got[0], "POST /api/clusters/clusters/web/machines/m1/boot-log") {
		t.Errorf("refresh sent %v", got)
	}
}

// A refresh the controller never answers fails, since the log it would print is an old one.
func TestClusterBootLogRefreshFailsWhenTheControllerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	api := &parityAPI{never: true}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	out, err := runCluster(t, srv.URL, parityToken, "machine", "boot-log", "web", "m1", "--refresh", "--timeout", "1ms")
	if err == nil || !strings.Contains(err.Error(), "did not read the boot log within 1ms") || strings.Contains(out, "Boot log of") {
		t.Errorf("refresh = %q, %v", out, err)
	}
}
