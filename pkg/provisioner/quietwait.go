package provisioner

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
)

// peerWait is how long a controller waits before it looks again at a peer that is not there yet.
const peerWait = 15 * time.Second

// unansweredWait starts the message of a step that waits for a peer that is not there yet.
const unansweredWait = "waits for an answer: "

// notThereMarks are the texts of a failure to reach a peer, for the errors that carry them as text
// only: a discovery failure, a webhook call, and a refusal that Windows words differently.
var notThereMarks = []string{
	"connection refused", "actively refused", "no route to host", "i/o timeout", "no endpoints available for service",
	"connection reset by peer", "\": EOF", "etcdserver: leader changed",
}

// notThereYet reports whether err means the other side is not there yet: a workload cluster's API
// server that refuses, times out or has no route, or a webhook whose service does not answer yet. An
// answer of the API, such as a 403, is not.
func notThereYet(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !notThereYet(e) {
				return false
			}
		}
		return true
	}
	var netErr net.Error
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	text := err.Error()
	if strings.Contains(text, "failed calling webhook") && strings.Contains(text, "context deadline exceeded") {
		return true
	}
	for _, mark := range notThereMarks {
		if strings.Contains(text, mark) {
			return true
		}
	}
	return false
}

// quietWait turns an error that means the other side is not there yet into a later look, logged once
// at debug level. Any other error is returned as it is.
func quietWait(ctx context.Context, result ctrl.Result, err error) (ctrl.Result, error) {
	if !notThereYet(err) {
		return result, err
	}
	ctrl.LoggerFrom(ctx).V(1).Info("the other side is not there yet, looking again", "after", peerWait.String(), "reason", err.Error())
	return ctrl.Result{RequeueAfter: peerWait}, nil
}
