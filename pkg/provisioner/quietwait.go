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

const peerWait = 15 * time.Second

var notThereMarks = []string{"connection refused", "actively refused", "no route to host", "i/o timeout", "no endpoints available for service"}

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

func quietWait(ctx context.Context, result ctrl.Result, err error) (ctrl.Result, error) {
	if !notThereYet(err) {
		return result, err
	}
	ctrl.LoggerFrom(ctx).V(1).Info("the other side is not there yet, looking again", "after", peerWait.String(), "reason", err.Error())
	return ctrl.Result{RequeueAfter: peerWait}, nil
}
