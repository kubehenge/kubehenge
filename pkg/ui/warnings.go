package ui

import (
	"context"
	"slices"
	"strings"

	"k8s.io/client-go/rest"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type warningsKey struct{}

func collectWarnings(ctx context.Context) (context.Context, *[]string) {
	got := &[]string{}
	return context.WithValue(ctx, warningsKey{}, got), got
}

type WarningHandler struct {
	Otherwise rest.WarningHandlerWithContext
}

func (h WarningHandler) HandleWarningHeaderWithContext(ctx context.Context, code int, agent, text string) {
	got, collecting := ctx.Value(warningsKey{}).(*[]string)
	if !collecting {
		h.Otherwise.HandleWarningHeaderWithContext(ctx, code, agent, text)
		return
	}
	if !strings.HasPrefix(text, provisioner.UpgradeWarningPrefix) && !slices.Contains(*got, text) {
		*got = append(*got, text)
	}
}
