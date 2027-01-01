package cli

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

const generationHeader = "X-Kubehenge-Generation"

var errClusterChanged = errors.New("the cluster changed meanwhile: run the command again")

type generationKey struct{}

func withGeneration(ctx context.Context, generation int64) context.Context {
	return context.WithValue(ctx, generationKey{}, generation)
}

func setGeneration(ctx context.Context, req *http.Request) {
	if generation, ok := ctx.Value(generationKey{}).(int64); ok && generation != 0 && req.Method == http.MethodPatch {
		req.Header.Set(generationHeader, strconv.FormatInt(generation, 10))
	}
}
