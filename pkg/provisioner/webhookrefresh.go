package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ValidatingWebhookName is the chart's ValidatingWebhookConfiguration.
	ValidatingWebhookName = "kubehenge"
	// MutatingWebhookName is the chart's MutatingWebhookConfiguration.
	MutatingWebhookName = "00-kubehenge"

	// CABundleSeenAnnotation holds the hash of the CA bundles the controller has had the API server
	// rebuild its webhook clients for.
	CABundleSeenAnnotation = "kubehenge.dev/ca-bundle-seen"

	// caBundleSettle is how long a CA bundle stays as it is before the write: an evaluation in
	// flight never takes that long, so the write lands after any stale store.
	caBundleSettle = 10 * time.Second
)

// WebhookRefresh follows every change of the CA bundles of one of the chart's webhook configurations
// with one more write. Because of Kubernetes issue 142374 the API server can keep webhook clients
// built from the configuration as it was before cert-manager injected the CA, and rebuilds them
// only when the configuration is written again.
type WebhookRefresh struct {
	Client client.Client
	// Reader reads the object fresh, past the cache.
	Reader client.Reader
	// New makes an empty configuration of the kind named Name.
	New  func() client.Object
	Name string
	// Now is the clock, time.Now when nil.
	Now func() time.Time

	seen *caBundleSeen
}

type caBundleSeen struct {
	hash    string
	since   time.Time
	written bool
}

// SetupWithManager registers the reconciler for the one configuration, named Name.
func (r *WebhookRefresh) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(r.New()).
		Named("webhook-ca-refresh-" + r.Name).
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the webhook refresh of %s: %w", r.Name, err)
	}
	return nil
}

// Reconcile implements reconcile.Reconciler.
func (r *WebhookRefresh) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Name != r.Name {
		return ctrl.Result{}, nil
	}
	obj := r.New()
	if err := r.Client.Get(ctx, req.NamespacedName, obj); err != nil {
		return ctrl.Result{}, ignoreMissing(r.Name, err)
	}
	hash := caBundleHash(obj)
	if hash == "" || obj.GetAnnotations()[CABundleSeenAnnotation] == hash {
		r.seen = nil
		return ctrl.Result{}, nil
	}
	now := r.now()
	if r.seen == nil || r.seen.hash != hash {
		r.seen = &caBundleSeen{hash: hash, since: now}
	}
	if r.seen.written {
		return ctrl.Result{}, nil
	}
	if wait := caBundleSettle - now.Sub(r.seen.since); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	fresh := r.New()
	if err := r.Reader.Get(ctx, req.NamespacedName, fresh); err != nil {
		return ctrl.Result{}, ignoreMissing(r.Name, err)
	}
	if caBundleHash(fresh) != hash {
		// The cache is behind: its event for the newer object starts the wait again.
		r.seen = nil
		return ctrl.Result{}, nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{CABundleSeenAnnotation: hash}}})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("encoding the patch of %s: %w", r.Name, err)
	}
	if err := r.Client.Patch(ctx, fresh, client.RawPatch(types.MergePatchType, patch)); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("marking the CA bundle of %s: %w", r.Name, err)
	}
	r.seen.written = true
	return ctrl.Result{}, nil
}

func (r *WebhookRefresh) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func ignoreMissing(name string, err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return fmt.Errorf("reading %s: %w", name, err)
}

// caBundleHash hashes the CA bundles of all the configuration's webhooks. It is empty until every
// webhook has one.
func caBundleHash(obj client.Object) string {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return ""
	}
	webhooks, _, _ := unstructured.NestedSlice(content, "webhooks")
	if len(webhooks) == 0 {
		return ""
	}
	h := sha256.New()
	for _, w := range webhooks {
		webhook, ok := w.(map[string]any)
		if !ok {
			return ""
		}
		bundle, _, _ := unstructured.NestedString(webhook, "clientConfig", "caBundle")
		if bundle == "" {
			return ""
		}
		h.Write([]byte(bundle))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
