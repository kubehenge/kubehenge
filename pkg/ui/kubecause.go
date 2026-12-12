package ui

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"syscall"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// admissionDenial returns the message of a policy's denial, which arrives as a 403 like an RBAC
// refusal but is the policy's own answer. It is empty for any other error.
func admissionDenial(err error) string {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return ""
	}
	msg := status.Status().Message
	if strings.HasPrefix(msg, `admission webhook "`) && strings.Contains(msg, "denied the request") ||
		strings.Contains(msg, "ValidatingAdmissionPolicy") {
		return msg
	}
	return ""
}

// kubeCause names why a request to the management cluster failed and the next step, for the
// interface and, through its answers, the CLI. Other causes keep the plain "did not answer", with
// the real error in the journal under the reference id.
func kubeCause(err error) string {
	var unknownCA x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	var timeout net.Error
	switch {
	case errors.As(err, &unknownCA), errors.As(err, &invalid), errors.As(err, &host),
		strings.Contains(err.Error(), "x509:"), strings.Contains(err.Error(), "tls:"):
		return "the management cluster's certificate is not trusted. Check its CA and the appliance's clock."
	case apierrors.IsUnauthorized(err):
		return "the management cluster refused the interface's credential. It may have expired or been replaced: repair it as the troubleshooting guide says."
	case apierrors.IsForbidden(err) && admissionDenial(err) != "":
		return admissionDenial(err)
	case apierrors.IsForbidden(err):
		return "the management cluster denied the interface's account. Its RBAC lacks a right: reinstall the controller chart."
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err),
		errors.As(err, &timeout) && timeout.Timeout():
		return "the management cluster timed out. Check that its VMs run and that the appliance reaches them."
	case errors.Is(err, syscall.ECONNREFUSED), strings.Contains(err.Error(), "refused"):
		return "the management cluster refused the connection. Check that its API server runs."
	}
	return "the management cluster did not answer"
}
