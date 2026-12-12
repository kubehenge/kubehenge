package provisioner

import (
	"context"
	"errors"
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

func TestValidatorHoldsGitOpsToWhoMayReadTheKubeconfig(t *testing.T) {
	t.Parallel()
	const (
		on    = `{"enabled":true,"repository":{"url":"https://git.example.org/a.git"}}`
		moved = `{"enabled":true,"repository":{"url":"https://git.example.org/b.git"}}`
	)
	gitops := func(value string) *clusterv1.Cluster {
		return withAddons(storageCluster(), map[string]string{gitopsVariable: value})
	}
	var asked []authorizationv1.ResourceAttributes
	allowed := false
	kube := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
		review, ok := obj.(*authorizationv1.SubjectAccessReview)
		if !ok {
			return errors.New("not a review")
		}
		asked = append(asked, *review.Spec.ResourceAttributes)
		review.Status.Allowed = allowed
		return nil
	}}).Build()
	v := &ClusterValidator{Hooks: &Hooks{Client: kube, ClassNamespace: "kubehenge-system"}}
	as := func(user string) context.Context {
		var req admission.Request
		req.UserInfo = authenticationv1.UserInfo{Username: user}
		return admission.NewContextWithRequest(t.Context(), req)
	}

	if err := v.validateGitOpsRight(as("alice"), nil, gitops(on)).ToAggregate(); err == nil || !strings.Contains(err.Error(), "web-kubeconfig") {
		t.Errorf("a user without the right switched GitOps on: %v", err)
	}
	if len(asked) != 1 || asked[0].Namespace != "team-a" || asked[0].Name != "web-kubeconfig" || asked[0].Resource != "secrets" || asked[0].Verb != "get" {
		t.Errorf("asked %+v", asked)
	}
	allowed = true
	if errs := v.validateGitOpsRight(as("alice"), nil, gitops(on)); len(errs) > 0 {
		t.Errorf("a user with the right: %v", errs)
	}

	asked, allowed = nil, false
	if errs := v.validateGitOpsRight(as("alice"), gitops(on), gitops(on)); len(errs) > 0 {
		t.Errorf("GitOps left as it was: %v", errs)
	}
	if errs := v.validateGitOpsRight(as("alice"), gitops(on), withAddons(storageCluster(), nil)); len(errs) > 0 {
		t.Errorf("GitOps switched off: %v", errs)
	}
	if errs := v.validateGitOpsRight(as("system:serviceaccount:kubehenge-system:kubehenge-interface"), gitops(on), gitops(moved)); len(errs) > 0 {
		t.Errorf("the interface: %v", errs)
	}
	if errs := v.validateGitOpsRight(as("system:serviceaccount:kubehenge-system:kubehenge-controller"), gitops(on), gitops(moved)); len(errs) > 0 {
		t.Errorf("the controller: %v", errs)
	}
	if len(asked) != 0 {
		t.Errorf("asked %+v for a change that needs no check", asked)
	}
	const flux = `{"enabled":true,"engine":"flux","repository":{"url":"https://git.example.org/a.git"}}`
	if errs := v.validateGitOpsRight(as("alice"), gitops(on), gitops(flux)); len(errs) == 0 {
		t.Error("a user without the right changed the engine")
	}
	if errs := v.validateGitOpsRight(as("alice"), gitops(on), gitops(moved)); len(errs) == 0 {
		t.Error("a user without the right moved the repository")
	}
}
