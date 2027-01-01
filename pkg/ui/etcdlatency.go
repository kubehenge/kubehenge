package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
)

const (
	slowStorageShare = 0.01
	slowWindow       = time.Minute
	slowMinRequests  = 50
	slowSeconds      = 1.0
)

type etcdReading struct {
	at      time.Time
	buckets map[float64]float64
	total   float64
}

func parseEtcdReading(text string, at time.Time) (etcdReading, bool) {
	const prefix = "etcd_request_duration_seconds_bucket{"
	r := etcdReading{at: at, buckets: map[float64]float64{}}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		_, rest, _ := strings.Cut(line, "le=\"")
		le, rest, ok := strings.Cut(rest, "\"")
		if !ok {
			continue
		}
		_, val, ok := strings.Cut(rest, "} ")
		if !ok {
			continue
		}
		n, err := strconv.ParseFloat(strings.Fields(val)[0], 64)
		if err != nil {
			continue
		}
		if le == "+Inf" {
			r.total += n
			continue
		}
		edge, err := strconv.ParseFloat(le, 64)
		if err != nil {
			continue
		}
		r.buckets[edge] += n
	}
	return r, r.total > 0 && len(r.buckets) > 0
}

func (r etcdReading) slowEdge() float64 {
	best, first := 0.0, true
	for e := range r.buckets {
		if first || abs(e-slowSeconds) < abs(best-slowSeconds) {
			best, first = e, false
		}
	}
	return best
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func slowShare(prev, now etcdReading) (float64, float64, bool) {
	edge := now.slowEdge()
	pf, found := prev.buckets[edge]
	if !found {
		return 0, 0, false
	}
	requests := now.total - prev.total
	fast := now.buckets[edge] - pf
	if requests < 0 || fast < 0 || fast > requests {
		return 0, 0, false
	}
	if requests == 0 {
		return 0, 0, true
	}
	return (requests - fast) / requests, requests, true
}

type slowStorageView struct {
	Share float64 `json:"share"`
}

type slowStorageWatch struct {
	mu   sync.Mutex
	prev *etcdReading
	last *slowStorageView
}

func (w *slowStorageWatch) observe(now etcdReading) *slowStorageView {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.prev == nil || now.at.Sub(w.prev.at) < 0 {
		w.prev, w.last = &now, nil
		return nil
	}
	if now.at.Sub(w.prev.at) < slowWindow {
		return w.last
	}
	w.last = nil
	if share, n, ok := slowShare(*w.prev, now); ok && n >= slowMinRequests && share > slowStorageShare {
		w.last = &slowStorageView{Share: share}
	}
	w.prev = &now
	return w.last
}

func (s *Server) apiMetrics(ctx context.Context) ([]byte, error) {
	if s.APIMetrics != nil {
		return s.APIMetrics(ctx)
	}
	if s.NewClientset == nil {
		return nil, errors.New("no client of the management cluster")
	}
	cs, err := s.NewClientset()
	if err != nil {
		return nil, err
	}
	return metricsOf(ctx, cs)
}

func metricsOf(ctx context.Context, cs kubernetes.Interface) ([]byte, error) {
	body, err := cs.CoreV1().RESTClient().Get().AbsPath("/metrics").DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("the API server's metrics: %w", err)
	}
	return body, nil
}

func (s *Server) slowStorage(ctx context.Context) *slowStorageView {
	body, err := s.apiMetrics(ctx)
	if err != nil {
		s.Log.DebugContext(ctx, "reading the management cluster's etcd latency", "error", err)
		return nil
	}
	now, ok := parseEtcdReading(string(body), s.now())
	if !ok {
		return nil
	}
	return s.slow.observe(now)
}
