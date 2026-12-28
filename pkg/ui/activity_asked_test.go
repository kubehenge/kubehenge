package ui

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

func TestActivityNamesTheAssistantThatActed(t *testing.T) {
	t.Parallel()
	log := newActivityLog("", "")
	logger := withActivity(slog.New(slog.DiscardHandler), log)
	ctx := context.WithValue(t.Context(), askedKey{}, &assist.Request{Assistant: "Test runner", Person: "admin@pve"})
	logger.InfoContext(ctx, "deleted cluster", "user", "admin@pve", "cluster", "default/web")
	logger.InfoContext(ctx, "paused cluster", "user", "dana@pve")
	got, err := log.since(time.Time{}, activityShown, func(*activityEntry) bool { return true })
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, e := range got {
		own := e.User == "admin@pve"
		if (e.Assistant == "Test runner") != own || (e.Details["assistant"] == "Test runner") == own {
			t.Errorf("entry of %s: assistant %q, details %v", e.User, e.Assistant, e.Details)
		}
	}
}
