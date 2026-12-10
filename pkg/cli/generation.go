package cli

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// generationHeader carries the generation of the cluster a change was built from, as the web
// interface sends it. The interface answers 412 when the cluster's spec has changed since.
const generationHeader = "X-Kubehenge-Generation"

var errClusterChanged = errors.New("the cluster changed meanwhile: run the command again")

type generationKey struct{}

// withGeneration makes the cluster changes sent with ctx carry the generation they were built from.
// A generation of 0 means the change was built from no read.
func withGeneration(ctx context.Context, generation int64) context.Context {
	return context.WithValue(ctx, generationKey{}, generation)
}

// refusal is the error for an answer's message. The interface's 412 for a change made against an
// older generation says to reload, which a command cannot.
func refusal(req *http.Request, status int, message string) error {
	if status == http.StatusPreconditionFailed && req.Header.Get(generationHeader) != "" {
		return errClusterChanged
	}
	return errors.New(message)
}

// setGeneration puts the generation of ctx, if any, on a change of a cluster.
func setGeneration(ctx context.Context, req *http.Request) {
	if generation, ok := ctx.Value(generationKey{}).(int64); ok && generation != 0 && req.Method == http.MethodPatch {
		req.Header.Set(generationHeader, strconv.FormatInt(generation, 10))
	}
}
