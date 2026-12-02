package diagnose

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kubehenge/kubehenge/pkg/redact"
)

func untarManagement(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		name, ok := strings.CutPrefix(hdr.Name, "management/")
		if !ok {
			t.Errorf("%s is outside the bundle's directory", hdr.Name)
		}
		files[name] = string(data)
	}
}

// The management bundle holds the run's log, why the cluster is not ready, the warnings, and the
// logs whole, and nothing secret in any of them.
func TestWriteManagementHoldsTheRunAndNoSecret(t *testing.T) {
	t.Parallel()
	src := newSource(t)
	src.RunLog = func() []string { return []string{"Applying the management cluster", "password: hunter2"} }
	src.Explain = func(context.Context) []string {
		return []string{"The providers that are not ready:", "CoreProvider capi-system/cluster-api v1.12.0: Ready is False (token: abc)"}
	}
	var buf bytes.Buffer
	if err := WriteManagement(context.Background(), &buf, src); err != nil {
		t.Fatal(err)
	}
	files := untarManagement(t, buf.Bytes())
	for _, want := range []string{"run-log.txt", "failure.txt", "events.yaml", "manifest.txt", "logs/kubehenge-system/controller-1_controller.log"} {
		if _, ok := files[want]; !ok {
			t.Errorf("no %s in %v", want, keys(files))
		}
	}
	for name, data := range files {
		for _, secret := range []string{"hunter2", "token: abc"} {
			if strings.Contains(data, secret) {
				t.Errorf("%s holds %q", name, secret)
			}
		}
	}
	if !strings.Contains(files["failure.txt"], "CoreProvider capi-system/cluster-api") || !strings.Contains(files["run-log.txt"], redact.Mark) {
		t.Errorf("failure = %q, run log = %q", files["failure.txt"], files["run-log.txt"])
	}
	// The controller's log is kept whole, with the lines of every cluster.
	if log := files["logs/kubehenge-system/controller-1_controller.log"]; !strings.Contains(log, "team-b") || strings.Contains(log, "hunter2") {
		t.Errorf("log = %s", log)
	}
	// Only warnings, of every namespace.
	if events := files["events.yaml"]; !strings.Contains(events, "Machine/web-cp-a") || strings.Contains(events, "of web-2") {
		t.Errorf("events = %s", events)
	}
}

func TestReportURLCutsTheErrorAndKeepsTheVersions(t *testing.T) {
	t.Parallel()
	r := Report{
		Kubehenge: "0.14.2", Proxmox: "9.0.3", Distribution: "talos", Step: "Waiting for the providers",
		Error: strings.Repeat("ä error ", 3000),
	}
	got := r.URL()
	if len(got) > maxURL {
		t.Errorf("the address is %d bytes", len(got))
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("template") != "bug.yml" || q.Get("kubehenge") != "0.14.2" || q.Get("proxmox") != "9.0.3" || q.Get("distribution") != "Talos" {
		t.Errorf("query = %v", q)
	}
	what := q.Get("what")
	if !strings.Contains(what, "Waiting for the providers") || !strings.Contains(what, "…") || !utf8.ValidString(what) || !strings.Contains(what, "attached") {
		t.Errorf("what = %q", what)
	}
	shortReport := Report{Kubehenge: "1", Proxmox: "2", Step: "s", Error: "boom"}
	short := shortReport.URL()
	if !strings.Contains(short, "boom") || !strings.Contains(short, "not+about+a+workload+cluster") {
		t.Errorf("short = %s", short)
	}
}
