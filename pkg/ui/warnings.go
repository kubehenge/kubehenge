package ui

import (
	"context"
	"slices"
	"strings"

	"k8s.io/client-go/rest"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type warningsKey struct{}

// collectWarnings gathers what the API server warns of in the writes made with the returned context.
func collectWarnings(ctx context.Context) (context.Context, *[]string) {
	got := &[]string{}
	return context.WithValue(ctx, warningsKey{}, got), got
}

// WarningHandler gives the API server's warnings to the request that collects them, and any other to
// Otherwise.
type WarningHandler struct {
	Otherwise rest.WarningHandlerWithContext
}

// HandleWarningHeaderWithContext implements rest.WarningHandlerWithContext.
func (h WarningHandler) HandleWarningHeaderWithContext(ctx context.Context, code int, agent, text string) {
	got, collecting := ctx.Value(warningsKey{}).(*[]string)
	if !collecting {
		h.Otherwise.HandleWarningHeaderWithContext(ctx, code, agent, text)
		return
	}
	// The upgrade checks list the same findings, read live.
	if !strings.HasPrefix(text, provisioner.UpgradeWarningPrefix) && !slices.Contains(*got, text) {
		*got = append(*got, text)
	}
}
