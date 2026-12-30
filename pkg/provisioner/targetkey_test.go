package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func TestValidatorHoldsTheTargetsKeyToWhoMayReadIt(t *testing.T) {
	t.Parallel()
	const (
		own   = `{"enabled":true,"target":"store"}`
		taken = `{"enabled":true,"target":"store","sharedCredential":true}`
	)
	backups := func(value string) *clusterv1.Cluster {
		return withAddons(storageCluster(), map[string]string{backupsVariable: value})
	}
	var asked []string
	allowed := false
	kube := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
		review, ok := obj.(*authorizationv1.SubjectAccessReview)
		if !ok {
			return errors.New("not a review")
		}
		a := review.Spec.ResourceAttributes
		asked = append(asked, strings.Join([]string{a.Verb, a.Resource, a.Namespace, a.Name}, " "))
		review.Status.Allowed = allowed
		return nil
	}}).Build()
	v := &ClusterValidator{Hooks: &Hooks{Client: kube, ClassNamespace: "kubehenge-system", CredentialNamespace: "kubehenge-system"}}
	as := func(user string) context.Context {
		var req admission.Request
		req.UserInfo = authenticationv1.UserInfo{Username: user}
		return admission.NewContextWithRequest(t.Context(), req)
	}

	if err := v.validateTargetKeyRight(as("alice"), backups(own), backups(taken)).ToAggregate(); err == nil || !strings.Contains(err.Error(), "kubehenge-backup-target-store") {
		t.Errorf("a user without the right took the target's key: %v", err)
	}
	if want := []string{"get secrets kubehenge-system kubehenge-backup-target-store"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q", asked)
	}
	allowed = true
	if errs := v.validateTargetKeyRight(as("alice"), nil, backups(taken)); len(errs) > 0 {
		t.Errorf("a user with the right: %v", errs)
	}
	asked, allowed = nil, false
	for name, errs := range map[string]int{
		"left as it was": len(v.validateTargetKeyRight(as("alice"), backups(taken), backups(taken))),
		"not taken":      len(v.validateTargetKeyRight(as("alice"), nil, backups(own))),
		"the interface":  len(v.validateTargetKeyRight(as("system:serviceaccount:kubehenge-system:kubehenge-interface"), nil, backups(taken))),
		"the controller": len(v.validateTargetKeyRight(as("system:serviceaccount:kubehenge-system:kubehenge-controller"), nil, backups(taken))),
	} {
		if errs > 0 {
			t.Errorf("%s: refused", name)
		}
	}
	if len(asked) != 0 {
		t.Errorf("asked %q for a change that needs no check", asked)
	}
}
