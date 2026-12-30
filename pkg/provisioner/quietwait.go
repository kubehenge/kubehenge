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

const peerWait = 15 * time.Second

const conflictWait = time.Second

const unansweredWait = "waits for an answer: "

var notThereMarks = []string{
	"connection refused", "actively refused", "no route to host", "i/o timeout", "no endpoints available for service",
	"connection reset by peer", "\": EOF", "etcdserver: leader changed",
	"http2: client connection force closed", "http2: client connection lost",
}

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

func changedMeanwhile(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return !slices.ContainsFunc(joined.Unwrap(), func(e error) bool { return !changedMeanwhile(e) })
	}
	return apierrors.IsConflict(err)
}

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

func logFailure(log logr.Logger, err error, msg string, keysAndValues ...any) {
	if Passing(err) {
		log.Info(msg+": looking again", append(keysAndValues, "reason", err.Error())...)
		return
	}
	log.Error(err, msg, keysAndValues...)
}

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
