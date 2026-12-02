package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// etcdMetrics is the API server's histogram with fast requests and slow ones, the slow ones counted
// only in +Inf and the 2 s bucket.
func etcdMetrics(fast, slow int) string {
	total := fast + slow
	return fmt.Sprintf(`# TYPE etcd_request_duration_seconds histogram
etcd_request_duration_seconds_bucket{operation="get",type="pods",le="0.1"} %[1]d
etcd_request_duration_seconds_bucket{operation="get",type="pods",le="1"} %[1]d
etcd_request_duration_seconds_bucket{operation="get",type="pods",le="2"} %[2]d
etcd_request_duration_seconds_bucket{operation="get",type="pods",le="+Inf"} %[2]d
etcd_request_duration_seconds_sum{operation="get",type="pods"} 1
etcd_request_duration_seconds_count{operation="get",type="pods"} %[2]d
etcd_request_duration_seconds_bucket{operation="update",type="nodes",le="1"} 0
etcd_request_duration_seconds_bucket{operation="update",type="nodes",le="+Inf"} 0
`, fast, total)
}

func reading(t *testing.T, text string, at time.Time) etcdReading {
	t.Helper()
	r, ok := parseEtcdReading(text, at)
	if !ok {
		t.Fatal("no reading in the text")
	}
	return r
}

func TestSlowStorageWindow(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		first, second string
		gap           time.Duration
		slow          bool
	}{
		"slow":      {etcdMetrics(100, 0), etcdMetrics(200, 20), 2 * time.Minute, true},
		"fast":      {etcdMetrics(100, 0), etcdMetrics(300, 1), 2 * time.Minute, false},
		"too few":   {etcdMetrics(100, 0), etcdMetrics(110, 10), 2 * time.Minute, false},
		"too soon":  {etcdMetrics(100, 0), etcdMetrics(200, 20), 10 * time.Second, false},
		"restarted": {etcdMetrics(1000, 0), etcdMetrics(10, 5), 2 * time.Minute, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var w slowStorageWatch
			if got := w.observe(reading(t, tc.first, t0)); got != nil {
				t.Fatalf("one reading found %v", got)
			}
			got := w.observe(reading(t, tc.second, t0.Add(tc.gap)))
			if (got != nil) != tc.slow {
				t.Fatalf("finding = %v, want slow %v", got, tc.slow)
			}
		})
	}
}

func TestSlowStorageKeptWithinWindow(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	var w slowStorageWatch
	w.observe(reading(t, etcdMetrics(100, 0), t0))
	if w.observe(reading(t, etcdMetrics(200, 20), t0.Add(2*time.Minute))) == nil {
		t.Fatal("no finding after the window")
	}
	if w.observe(reading(t, etcdMetrics(201, 20), t0.Add(2*time.Minute+5*time.Second))) == nil {
		t.Fatal("the finding was dropped by a read inside the window")
	}
}

func TestManagementHealthSlowStorage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, managementNodeObject("mgmt-1", "True", ""))
	texts := []string{etcdMetrics(100, 0), etcdMetrics(200, 20)}
	var calls int
	h.server.APIMetrics = func(context.Context) ([]byte, error) {
		defer func() { calls++ }()
		return []byte(texts[min(calls, len(texts)-1)]), nil
	}
	if got := readHealth(t, h, "admin@pve", http.StatusOK); got.SlowStorage != nil || !got.Answers {
		t.Fatalf("first reading: %+v", got)
	}
	h.clock = h.clock.Add(2 * time.Minute)
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	if got.SlowStorage == nil || got.SlowStorage.Share < 0.09 {
		t.Fatalf("second reading: %+v", got.SlowStorage)
	}
}

func TestManagementHealthWithoutMetrics(t *testing.T) {
	t.Parallel()
	h := newHarness(t, managementNodeObject("mgmt-1", "True", ""))
	h.server.APIMetrics = func(context.Context) ([]byte, error) { return nil, errors.New("forbidden") }
	got := readHealth(t, h, "admin@pve", http.StatusOK)
	if got.SlowStorage != nil || !got.Answers || got.Error != "" {
		t.Fatalf("a failed metrics read changed the answer: %+v", got)
	}
}
