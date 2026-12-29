package provisioner

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// peerWait is how long a controller waits before it looks again at a peer that is not there yet.
const peerWait = 15 * time.Second

// conflictWait is how long a controller waits before it reads a changed object again.
const conflictWait = time.Second

// unansweredWait starts the message of a step that waits for a peer that is not there yet.
const unansweredWait = "waits for an answer: "

// notThereMarks are the texts of a failure to reach a peer, for the errors that carry them as text
// only: a discovery failure, a webhook call, and a refusal that Windows words differently.
var notThereMarks = []string{
	"connection refused", "actively refused", "no route to host", "i/o timeout", "no endpoints available for service",
	"connection reset by peer", "\": EOF", "etcdserver: leader changed",
	"http2: client connection force closed", "http2: client connection lost",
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

// changedMeanwhile reports whether err is only writes refused because the object changed since it
// was read.
func changedMeanwhile(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return !slices.ContainsFunc(joined.Unwrap(), func(e error) bool { return !changedMeanwhile(e) })
	}
	return apierrors.IsConflict(err)
}

// Passing reports whether err is a state that passes by itself: a peer or a Proxmox VE node that
// does not answer, or a write or request the API server asks to repeat. A refusal of credentials, a
// right or a certificate by this side is not, while a 596, a failed handshake between nodes, is.
func Passing(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return !slices.ContainsFunc(joined.Unwrap(), func(e error) bool { return !Passing(e) })
	}
	if apiErr, ok := errors.AsType[*pve.APIError](err); ok && strings.HasPrefix(apiErr.Status, "503") {
		return true
	}
	return notThereYet(err) || pve.NodeUnreachable(err) || apierrors.IsConflict(err) || apierrors.IsTimeout(err) ||
		apierrors.IsServerTimeout(err) || apierrors.IsServiceUnavailable(err) || apierrors.IsTooManyRequests(err)
}

// logFailure logs a failed round of a poller, at info level where the next round heals it.
func logFailure(log logr.Logger, err error, msg string, keysAndValues ...any) {
	if Passing(err) {
		log.Info(msg+": looking again", append(keysAndValues, "reason", err.Error())...)
		return
	}
	log.Error(err, msg, keysAndValues...)
}

// quietWait turns an error that the next look heals into that look: one that means the other side is
// not there yet, or a write refused because the object changed. Any other error is returned as it is.
func quietWait(ctx context.Context, result ctrl.Result, err error) (ctrl.Result, error) {
	if changedMeanwhile(err) {
		ctrl.LoggerFrom(ctx).Info("the object changed meanwhile, looking again", "reason", err.Error())
		return ctrl.Result{RequeueAfter: conflictWait}, nil
	}
	if !notThereYet(err) {
		return result, err
	}
	ctrl.LoggerFrom(ctx).V(1).Info("the other side is not there yet, looking again", "after", peerWait.String(), "reason", err.Error())
	return ctrl.Result{RequeueAfter: peerWait}, nil
}
