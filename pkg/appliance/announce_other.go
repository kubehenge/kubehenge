//go:build !linux

package appliance

import (
	"context"
	"log/slog"
)

func systemAnnouncer(context.Context, *slog.Logger) *Announcer { return nil }
