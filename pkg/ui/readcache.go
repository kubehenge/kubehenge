package ui

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	readCacheKeep = time.Minute
	clusterReads  = 4
)

type readCache[T any] struct {
	mu        sync.Mutex
	byCluster map[string]*cachedRead[T]
}

type cachedRead[T any] struct {
	done     chan struct{}
	inFlight bool
	view     T
	at       time.Time
}

func (rc *readCache[T]) get(ctx context.Context, key string, fresh time.Duration, now func() time.Time, read func(context.Context) T) (T, error) {
	rc.mu.Lock()
	r, ok := rc.byCluster[key]
	if !ok || !r.inFlight && now().Sub(r.at) >= fresh {
		r = &cachedRead[T]{done: make(chan struct{}), inFlight: true}
		if rc.byCluster == nil {
			rc.byCluster = map[string]*cachedRead[T]{}
		}
		for k, kept := range rc.byCluster {
			if !kept.inFlight && now().Sub(kept.at) > readCacheKeep {
				delete(rc.byCluster, k)
			}
		}
		rc.byCluster[key] = r
		detached := context.WithoutCancel(ctx)
		go func() {
			v := read(detached)
			rc.mu.Lock()
			r.view, r.at, r.inFlight = v, now(), false
			rc.mu.Unlock()
			close(r.done)
		}()
	}
	rc.mu.Unlock()
	select {
	case <-r.done:
		rc.mu.Lock()
		defer rc.mu.Unlock()
		return r.view, nil
	case <-ctx.Done():
		var none T
		return none, fmt.Errorf("waiting for the cluster's read: %w", ctx.Err())
	}
}

func (rc *readCache[T]) drop(key string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	delete(rc.byCluster, key)
}

func (rc *readCache[T]) forget(key string, failed func(T) bool) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if r, ok := rc.byCluster[key]; ok && !r.inFlight && failed(r.view) {
		delete(rc.byCluster, key)
	}
}
