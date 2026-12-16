package cli

import (
	"cmp"
	"context"
	"fmt"
	"time"
)

// follow asks poll again every appliancePoll until it says the thing followed has ended, and returns
// the verdict it gave, for at most timeout. A poll that is not done returns the error of a failed read
// or nil. Failed reads are ridden out for pollOutage, as a restarting service needs, and a stop
// says that what is followed goes on in where.
func follow(ctx context.Context, timeout time.Duration, what, where string, poll func(context.Context) (done bool, err error)) error {
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("%s did not end within %s", what, timeout))
	defer cancel()
	stopped := func(err error) error {
		return fmt.Errorf("stopped following %s, which goes on in %s: %w", what, where, cmp.Or(context.Cause(ctx), err))
	}
	var failingSince time.Time
	for {
		done, err := poll(ctx)
		switch {
		case done:
			return err
		case err == nil:
			failingSince = time.Time{}
		default:
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			if ctx.Err() != nil || time.Since(failingSince) > pollOutage {
				return stopped(err)
			}
		}
		if err = pause(ctx); err != nil {
			return stopped(err)
		}
	}
}
