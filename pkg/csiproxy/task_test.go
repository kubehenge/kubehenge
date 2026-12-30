package csiproxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestTaskStatusSendsTheUPIDOnce(t *testing.T) {
	t.Parallel()
	const upid = "UPID:pve:00003D54:0002E631:6B0E13EE:qmconfig:104:kubehenge.e2e-team.web@pve!cluster:"
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		writeData(w, map[string]any{"status": "stopped", "exitstatus": "OK"})
	}))
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := &pve{base: base, transport: http.DefaultTransport, header: http.Header{}}
	status, err := c.taskStatus(t.Context(), "pve", upid, time.Millisecond)
	if err != nil || status != "OK" {
		t.Fatalf("status %q, error %v", status, err)
	}
	if want := "/api2/json/nodes/pve/tasks/" + upid + "/status"; got != want {
		t.Errorf("Proxmox VE read the path %q, want %q", got, want)
	}
}
