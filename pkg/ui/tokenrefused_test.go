package ui

import (
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Reconnect is offered for as long as a read is refused, whatever the token's own dates say.
func TestSetupTellsThatTheTokenIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	if err := a.RequirePassphrase(t.Context(), statePassphrase, statePassphrase); err != nil {
		t.Fatal(err)
	}
	refuse := true
	h.server.NewClientset = func() (kubernetes.Interface, error) {
		kube := kubefake.NewClientset()
		if refuse {
			kube.PrependReactor("get", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewUnauthorized("refused")
			})
		}
		return kube, nil
	}
	b := h.browser()
	b.signIn("admin@pve")
	if got := b.do("GET", "/api/setup", "").Body.String(); !strings.Contains(got, `"tokenRefused":true`) {
		t.Errorf("a refused read: setup = %s", got)
	}
	refuse = false
	if got := b.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, "tokenRefused") {
		t.Errorf("a read that works: setup = %s", got)
	}
}
