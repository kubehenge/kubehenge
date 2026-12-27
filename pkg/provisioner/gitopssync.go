package provisioner

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// GitOpsNotSyncedCondition on a Cluster says that the engine has not synced the repository for
	// gitOpsSyncGrace, with the engine's message.
	GitOpsNotSyncedCondition = "GitOpsNotSynced"
	// GitOpsSyncFailing is its reason.
	GitOpsSyncFailing = "SyncFailing"
	gitOpsSyncGrace   = 10 * time.Minute

	// fluxSyncName is what the Flux Operator names the GitRepository and Kustomization it makes.
	fluxSyncName = "flux-system"
)

var (
	fluxGitRepositoryGVK = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository"}
	fluxKustomizationGVK = schema.GroupVersionKind{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}
)

// keepGitOpsSync reads what the engine reports of the sync Kubehenge started and sets the Cluster's
// GitOpsNotSyncedCondition, or takes it off. It reports whether the sync is failing but within the
// grace, so that it is looked at again.
func (r *Reconciler) keepGitOpsSync(ctx context.Context, cluster *clusterv1.Cluster, c client.Client, g *GitOps, knownHosts string) (bool, error) {
	gvks := []schema.GroupVersionKind{applicationGVK}
	if g.engine() == flux {
		gvks = []schema.GroupVersionKind{fluxGitRepositoryGVK, fluxKustomizationGVK}
	}
	var objects []*unstructured.Unstructured
	for _, gvk := range gvks {
		o := &unstructured.Unstructured{}
		o.SetGroupVersionKind(gvk)
		name := bootstrapApplication
		if g.engine() == flux {
			name = fluxSyncName
		}
		switch err := c.Get(ctx, client.ObjectKey{Namespace: g.namespace(), Name: name}, o); {
		case apierrors.IsNotFound(err) || meta.IsNoMatchError(err):
		case err != nil:
			return false, fmt.Errorf("reading the %s: %w", gvk.Kind, err)
		default:
			objects = append(objects, o)
		}
	}
	cond, young := gitOpsNotSynced(objects, r.now())
	if cond == nil && !young {
		if err := r.offerHostKeys(ctx, cluster, nil); err != nil {
			return false, err
		}
	} else if g.sshURL() && saysHostKey(objects) {
		changed, err := r.checkHostKey(ctx, cluster, g, knownHosts)
		if err != nil {
			return false, err
		}
		if changed != "" {
			cond, young = &metav1.Condition{Type: GitOpsNotSyncedCondition, Status: metav1.ConditionTrue, Reason: GitOpsSyncFailing, Message: changed}, false
		}
	}
	return young, r.setGitOpsSync(ctx, cluster, cond)
}

// gitOpsNotSynced is the condition for the first object whose failure has lasted gitOpsSyncGrace by
// the engine's own lastTransitionTime, nil otherwise. It reports whether some failure is within the
// grace. An Argo CD condition whose type ends in Error is a failure, a Flux object is one while
// Ready is False.
func gitOpsNotSynced(objects []*unstructured.Unstructured, now time.Time) (*metav1.Condition, bool) {
	young := false
	for _, o := range objects {
		conditions, _, _ := unstructured.NestedSlice(o.Object, "status", "conditions")
		for _, raw := range conditions {
			entry, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if !syncFailing(o, entry) {
				continue
			}
			since, err := time.Parse(time.RFC3339, fmt.Sprint(entry["lastTransitionTime"]))
			if err != nil || now.Sub(since) < gitOpsSyncGrace {
				young = true
				continue
			}
			message, ok := entry["message"].(string)
			if !ok || message == "" {
				message = "the engine has not synced the repository"
			}
			return &metav1.Condition{Type: GitOpsNotSyncedCondition, Status: metav1.ConditionTrue, Reason: GitOpsSyncFailing, Message: message}, false
		}
	}
	return nil, young
}

// hostKeyError is how go-git and OpenSSH word a host key they do not take.
var hostKeyError = regexp.MustCompile(`(?i)host key|knownhosts:|host identification`)

// saysHostKey reports whether a failure of the engine's objects is about the host's key.
func saysHostKey(objects []*unstructured.Unstructured) bool {
	for _, o := range objects {
		conditions, _, _ := unstructured.NestedSlice(o.Object, "status", "conditions")
		for _, raw := range conditions {
			entry, ok := raw.(map[string]any)
			if ok && syncFailing(o, entry) && hostKeyError.MatchString(fmt.Sprint(entry["message"])) {
				return true
			}
		}
	}
	return false
}

// syncFailing reports whether a condition of the engine's object is a failure.
func syncFailing(o *unstructured.Unstructured, entry map[string]any) bool {
	if o.GroupVersionKind() == applicationGVK {
		return strings.HasSuffix(fmt.Sprint(entry["type"]), "Error")
	}
	return entry["type"] == readyConditionType && entry["status"] == string(metav1.ConditionFalse)
}

func (r *Reconciler) setGitOpsSync(ctx context.Context, cluster *clusterv1.Cluster, cond *metav1.Condition) error {
	_, err := keepCondition(ctx, r.Client, r.Reader, cluster, GitOpsNotSyncedCondition, cond)
	return err
}
