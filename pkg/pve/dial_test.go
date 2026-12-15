package pve

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// shortDialWait is not parallel: it sets package variables that parallel tests do not read while
// it runs.
func shortDialWait(t *testing.T, lookup func(context.Context, string) ([]string, error)) {
	t.Helper()
	oldWait, oldLookup := dialWait, lookupHost
	dialWait = 100 * time.Millisecond
	lookupHost = lookup
	t.Cleanup(func() { dialWait, lookupHost = oldWait, oldLookup })
}

func dialThroughTransport(t *testing.T, address string) error {
	t.Helper()
	c, err := sharedTransport(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := c.reads.DialContext(context.Background(), "tcp", address)
	if err == nil {
		_ = conn.Close()
	}
	return err
}

func listenLoopback(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestDialSlowLookupIsNotBoundByConnectWait(t *testing.T) { //nolint:paralleltest // sets package variables that parallel tests would race on
	port := listenLoopback(t)
	shortDialWait(t, func(ctx context.Context, _ string) ([]string, error) {
		select {
		case <-time.After(3 * dialWait):
			return []string{"127.0.0.1"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	if err := dialThroughTransport(t, net.JoinHostPort("pve", port)); err != nil {
		t.Fatalf("a lookup slower than the connect wait failed the dial: %v", err)
	}
}

func TestDialTriesNextResolvedAddress(t *testing.T) { //nolint:paralleltest // sets package variables that parallel tests would race on
	port := listenLoopback(t)
	// 127.0.0.2 on the live port is refused, since the listener is bound to 127.0.0.1 only.
	shortDialWait(t, func(context.Context, string) ([]string, error) {
		return []string{"127.0.0.2", "127.0.0.1"}, nil
	})
	if err := dialThroughTransport(t, net.JoinHostPort("pve", port)); err != nil {
		t.Fatalf("the live second address was not reached: %v", err)
	}
}

func TestDialIPLiteralSkipsLookup(t *testing.T) { //nolint:paralleltest // sets package variables that parallel tests would race on
	port := listenLoopback(t)
	var calls atomic.Int32
	shortDialWait(t, func(context.Context, string) ([]string, error) {
		calls.Add(1)
		return nil, errors.New("lookup must not run")
	})
	if err := dialThroughTransport(t, net.JoinHostPort("127.0.0.1", port)); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the lookup ran %d times for an IP literal", n)
	}
}
