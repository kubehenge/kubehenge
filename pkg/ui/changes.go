package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	changeBeat   = 25 * time.Second
	changeGap    = time.Second
	rewatchAfter = 5 * time.Second
)

type changes struct {
	mu      sync.Mutex
	streams map[chan struct{}]struct{}
	closed  bool
}

func (c *changes) listen() (<-chan struct{}, func()) {
	told := make(chan struct{}, 1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		close(told)
		return told, func() {}
	}
	if c.streams == nil {
		c.streams = map[chan struct{}]struct{}{}
	}
	c.streams[told] = struct{}{}
	return told, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.streams, told)
	}
}

func (c *changes) tell() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for told := range c.streams {
		select {
		case told <- struct{}{}:
		default:
		}
	}
}

func (c *changes) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for told := range c.streams {
		close(told)
	}
	c.streams = nil
}

var watchedLists = []func() client.ObjectList{
	func() client.ObjectList { return &clusterv1.ClusterList{} },
	func() client.ObjectList { return &clusterv1.MachineList{} },
}

func (s *Server) watchChanges(ctx context.Context) {
	defer s.changes.close()
	failed := ""
	for {
		if kube, ok := s.currentKube().(client.WithWatch); ok {
			err := s.watchRound(ctx, kube)
			if text := fmt.Sprint(err); err != nil && text != failed {
				s.Log.Warn("watching the clusters for the interface's pages failed; they poll meanwhile", "error", err)
				failed = text
			} else if err == nil {
				failed = ""
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(rewatchAfter):
		}
	}
}

func (s *Server) watchRound(ctx context.Context, kube client.WithWatch) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, len(watchedLists))
	watches := make([]watch.Interface, 0, len(watchedLists))
	defer func() {
		for _, w := range watches {
			w.Stop()
		}
	}()
	for _, newList := range watchedLists {
		w, err := watchFromNow(ctx, kube, newList)
		if err != nil {
			return err
		}
		watches = append(watches, w)
		go func() {
			for ev := range w.ResultChan() {
				if ev.Type == watch.Error {
					ended <- fmt.Errorf("the watch ended: %v", ev.Object)
					return
				}
				s.changes.tell()
			}
			ended <- nil
		}()
	}
	s.changes.tell()
	check := time.NewTicker(rewatchAfter)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-ended:
			return err
		case <-check.C:
			if s.currentKube() != kube {
				return nil
			}
		}
	}
}

func watchFromNow(ctx context.Context, kube client.WithWatch, newList func() client.ObjectList) (watch.Interface, error) { //nolint:ireturn // the client's own watch, of whichever kind
	list := newList()
	if err := kube.List(ctx, list, client.Limit(1)); err != nil {
		return nil, fmt.Errorf("listing to watch: %w", err)
	}
	w, err := kube.Watch(ctx, newList(), &client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: list.GetResourceVersion()}})
	if err != nil {
		return nil, fmt.Errorf("watching: %w", err)
	}
	return w, nil
}

func (s *Server) changeStream(w http.ResponseWriter, r *http.Request, _ user) {
	rc := http.NewResponseController(w)
	// The interface's write timeout bounds answers, and this one lasts as long as the page.
	if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	// Proxies such as nginx otherwise hold the events back until a buffer fills.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(text string) bool {
		if _, err := io.WriteString(w, text); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	told, stop := s.changes.listen()
	defer stop()
	beat := time.NewTicker(changeBeat)
	defer beat.Stop()
	if !send(": watching\n\n") {
		return
	}
	for {
		text, change := ": still watching\n\n", false
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
		case _, open := <-told:
			if !open {
				return
			}
			text, change = "event: clusters\ndata:\n\n", true
		}
		if s.sessions.lookup(r) == nil || !send(text) {
			return
		}
		if !change {
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(changeGap):
		}
	}
}
