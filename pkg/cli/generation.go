package cli

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

const (
	generationHeader = "X-Kubehenge-Generation"
	settingsHeader   = "X-Kubehenge-Settings"
)

var (
	errClusterChanged  = errors.New("the cluster changed meanwhile: run the command again")
	errSettingsChanged = errors.New("the management settings changed meanwhile: run the command again")
)

type (
	generationKey struct{}
	settingsKey   struct{}
)

func withGeneration(ctx context.Context, generation int64) context.Context {
	return context.WithValue(ctx, generationKey{}, generation)
}

func withSettingsStamp(ctx context.Context, stamp string) context.Context {
	return context.WithValue(ctx, settingsKey{}, stamp)
}

func setVersion(ctx context.Context, req *http.Request) {
	if generation, ok := ctx.Value(generationKey{}).(int64); ok && generation != 0 && req.Method == http.MethodPatch {
		req.Header.Set(generationHeader, strconv.FormatInt(generation, 10))
	}
	if stamp, ok := ctx.Value(settingsKey{}).(string); ok && stamp != "" && req.Method == http.MethodPost {
		req.Header.Set(settingsHeader, stamp)
	}
}
