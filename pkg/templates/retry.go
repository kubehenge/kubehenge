package templates

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const EgressHint = "check the proxy and Site CA in Setup"

func EgressFailure(err error) bool {
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); ok {
		return true
	}
	text := err.Error()
	return strings.Contains(text, "proxyconnect") || strings.Contains(text, "407 Proxy Authentication Required")
}

func MarkPassing(ctx context.Context, err error) error { return passing(ctx, err) }

func ProxyRefusal(err error) error {
	return lasting(fmt.Errorf("%w: %s", err, EgressHint))
}

type finalError struct{ err error }

func (e finalError) Error() string { return e.err.Error() }
func (e finalError) Unwrap() error { return e.err }

func lasting(err error) error { return finalError{err: err} }

func Final(err error) bool {
	_, ok := errors.AsType[finalError](err)
	return ok
}

type transientError struct{ err error }

func (e transientError) Error() string { return e.err.Error() }
func (e transientError) Unwrap() error { return e.err }

func Transient(err error) error { return transientError{err: err} }

func TransientStatus(code int) bool {
	return code >= http.StatusInternalServerError || code == http.StatusTooManyRequests || code == http.StatusRequestTimeout
}

func Retrying(ctx context.Context, attempts int, first time.Duration, try func() error) error {
	return retryingOn(ctx, realClock{}, attempts, first, try)
}

func retryingOn(ctx context.Context, c clock, attempts int, first time.Duration, try func() error) error {
	wait := first
	for attempt := 1; ; attempt++ {
		err := try()
		var mark transientError
		if err == nil || !errors.As(err, &mark) {
			return err
		}
		if attempt >= attempts || ctx.Err() != nil {
			return mark.err
		}
		if c.sleep(ctx, wait) != nil {
			return mark.err
		}
		wait *= 2
	}
}

type clock interface {
	now() time.Time
	sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) now() time.Time { return time.Now() }

func (realClock) sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("waiting: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

const (
	DefaultBuildAttempts = 3
	defaultBuildBackoff  = 2 * time.Minute
	buildBackoffFactor   = 4
)

type Retry struct {
	Attempts int
	Backoff  time.Duration
	Log      func(format string, args ...any)
	Sleep    func(ctx context.Context, d time.Duration) error
}

func (r *Retry) Do(ctx context.Context, what string, build func(context.Context) (int, error)) (int, error) {
	attempts := r.Attempts
	if attempts <= 0 {
		attempts = DefaultBuildAttempts
	}
	wait := r.Backoff
	if wait <= 0 {
		wait = defaultBuildBackoff
	}
	for attempt := 1; ; attempt++ {
		vmid, err := build(ctx)
		if err == nil || attempt == attempts || Final(err) || ctx.Err() != nil {
			if err != nil && attempt > 1 {
				return 0, fmt.Errorf("after %d attempts: %w", attempt, err)
			}
			return vmid, err
		}
		if r.Log != nil {
			r.Log("building %s failed (attempt %d of %d): %v; trying again in %s", what, attempt, attempts, err, wait)
		}
		if err := r.sleep(ctx, wait); err != nil {
			return 0, fmt.Errorf("building %s: %w", what, err)
		}
		wait *= buildBackoffFactor
	}
}

func (r *Retry) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("waiting to build again: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}
