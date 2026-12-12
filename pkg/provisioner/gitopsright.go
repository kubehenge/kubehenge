package provisioner

import (
	"context"
	"fmt"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// uiServiceAccount is the name of the web interface's service account in the class namespace.
const uiServiceAccount = "kubehenge-interface"

// validateGitOpsRight holds switching GitOps on, or changing what it reads or how, to those who may
// read the cluster's kubeconfig Secret, as the interface does: the repository's content runs in the
// cluster with the engine's rights. The interface and the controller have checked or made the change
// themselves.
func (v *ClusterValidator) validateGitOpsRight(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	if err != nil || !g.Enabled {
		return nil
	}
	if old != nil {
		if before, _, readErr := optionalVariable[GitOps](old, gitopsVariable); readErr == nil &&
			before.Enabled && before.Repository == g.Repository && before.Auth == g.Auth && before.ExistingSecret == g.ExistingSecret {
			return nil
		}
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil
	}
	for _, account := range []string{controllerAccount, uiServiceAccount} {
		if req.UserInfo.Username == "system:serviceaccount:"+v.Hooks.ClassNamespace+":"+account {
			return nil
		}
	}
	path := field.NewPath("spec", "topology", "variables").Key(gitopsVariable)
	secret := c.Name + "-kubeconfig"
	review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
		User: req.UserInfo.Username, Groups: req.UserInfo.Groups, UID: req.UserInfo.UID,
		Extra:              extraOf(req.UserInfo.Extra),
		ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: c.Namespace, Verb: "get", Resource: "secrets", Name: secret},
	}}
	if err := v.Hooks.Client.Create(ctx, review); err != nil {
		return field.ErrorList{field.InternalError(path, fmt.Errorf("checking your right to the cluster's kubeconfig: %w", err))}
	}
	if !review.Status.Allowed {
		return field.ErrorList{field.Forbidden(path, "needs the right to get the Secret "+secret+", since the repository's content runs in the cluster with the engine's rights")}
	}
	return nil
}

func extraOf(extra map[string]authenticationv1.ExtraValue) map[string]authorizationv1.ExtraValue {
	out := make(map[string]authorizationv1.ExtraValue, len(extra))
	for k, v := range extra {
		out[k] = authorizationv1.ExtraValue(v)
	}
	return out
}
