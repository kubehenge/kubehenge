package provisioner

import (
	"bytes"
	"context"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

type webhookRig struct {
	t       *testing.T
	c       client.Client
	r       *WebhookRefresh
	now     time.Time
	patches int
}

func newWebhookRig(t *testing.T, caBundle string, annotations map[string]string) *webhookRig {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	config := &admissionv1.ValidatingWebhookConfiguration{
		Webhooks: []admissionv1.ValidatingWebhook{{Name: "clusters.kubehenge.dev", ClientConfig: admissionv1.WebhookClientConfig{CABundle: []byte(caBundle)}}},
	}
	config.Name, config.Annotations, config.Labels = ValidatingWebhookName, annotations, map[string]string{"keep": "me"}
	rig := &webhookRig{t: t, now: time.Unix(1000, 0)}
	rig.c = fake.NewClientBuilder().WithScheme(scheme).WithObjects(config).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			rig.patches++
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	rig.r = &WebhookRefresh{
		Client: rig.c, Reader: rig.c, New: func() client.Object { return &admissionv1.ValidatingWebhookConfiguration{} }, Name: ValidatingWebhookName,
		Now: func() time.Time { return rig.now },
	}
	return rig
}

func (w *webhookRig) reconcile() ctrl.Result {
	w.t.Helper()
	var req ctrl.Request
	req.Name = ValidatingWebhookName
	res, err := w.r.Reconcile(context.Background(), req)
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

func (w *webhookRig) get() *admissionv1.ValidatingWebhookConfiguration {
	w.t.Helper()
	c := &admissionv1.ValidatingWebhookConfiguration{}
	if err := w.c.Get(context.Background(), client.ObjectKey{Name: ValidatingWebhookName}, c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *webhookRig) setCA(ca string) {
	w.t.Helper()
	c := w.get()
	c.Webhooks[0].ClientConfig.CABundle = []byte(ca)
	if err := w.c.Update(context.Background(), c); err != nil {
		w.t.Fatal(err)
	}
}

func hashOf(ca string) string {
	return caBundleHash(&admissionv1.ValidatingWebhookConfiguration{Webhooks: []admissionv1.ValidatingWebhook{{ClientConfig: admissionv1.WebhookClientConfig{CABundle: []byte(ca)}}}})
}

func TestWebhookRefreshWritesOnceAfterTheCAAppears(t *testing.T) {
	t.Parallel()
	w := newWebhookRig(t, "ca-1", nil)
	before := w.get()
	if res := w.reconcile(); res.RequeueAfter != caBundleSettle || w.patches != 0 {
		t.Fatalf("first look: requeue %v, patches %d", res.RequeueAfter, w.patches)
	}
	w.now = w.now.Add(caBundleSettle - time.Second)
	if res := w.reconcile(); res.RequeueAfter != time.Second || w.patches != 0 {
		t.Fatalf("before the wait is over: requeue %v, patches %d", res.RequeueAfter, w.patches)
	}
	w.now = w.now.Add(time.Second)
	w.reconcile()
	w.reconcile()
	if w.patches != 1 {
		t.Fatalf("patches = %d, want 1", w.patches)
	}
	after := w.get()
	if got := after.Annotations[CABundleSeenAnnotation]; got != hashOf("ca-1") {
		t.Fatalf("annotation = %q", got)
	}
	delete(after.Annotations, CABundleSeenAnnotation)
	if len(after.Annotations) == 0 {
		after.Annotations = before.Annotations
	}
	after.ResourceVersion = before.ResourceVersion
	if !equalObjects(before, after) {
		t.Fatalf("more than the annotation changed:\n%v\n%v", before, after)
	}
}

func equalObjects(a, b *admissionv1.ValidatingWebhookConfiguration) bool {
	return a.Name == b.Name && len(a.Labels) == len(b.Labels) && a.Labels["keep"] == b.Labels["keep"] &&
		len(a.Annotations) == len(b.Annotations) && bytes.Equal(a.Webhooks[0].ClientConfig.CABundle, b.Webhooks[0].ClientConfig.CABundle) &&
		a.Webhooks[0].Name == b.Webhooks[0].Name
}

func TestWebhookRefreshLeavesAMatchingAnnotationAlone(t *testing.T) {
	t.Parallel()
	w := newWebhookRig(t, "ca-1", map[string]string{CABundleSeenAnnotation: hashOf("ca-1")})
	w.reconcile()
	w.now = w.now.Add(time.Hour)
	w.reconcile()
	if w.patches != 0 {
		t.Fatalf("patches = %d", w.patches)
	}
}

func TestWebhookRefreshIgnoresAnEmptyCA(t *testing.T) {
	t.Parallel()
	w := newWebhookRig(t, "", nil)
	if res := w.reconcile(); res.RequeueAfter != 0 {
		t.Fatalf("requeue %v", res.RequeueAfter)
	}
	w.now = w.now.Add(time.Hour)
	w.reconcile()
	if w.patches != 0 {
		t.Fatalf("patches = %d", w.patches)
	}
}

func TestWebhookRefreshFollowsARotation(t *testing.T) {
	t.Parallel()
	w := newWebhookRig(t, "ca-1", nil)
	w.reconcile()
	w.now = w.now.Add(caBundleSettle)
	w.reconcile()
	w.setCA("ca-2")
	w.now = w.now.Add(time.Minute)
	w.reconcile()
	if w.patches != 1 {
		t.Fatalf("a changed CA is waited for again, patches = %d", w.patches)
	}
	w.now = w.now.Add(caBundleSettle)
	w.reconcile()
	if w.patches != 2 || w.get().Annotations[CABundleSeenAnnotation] != hashOf("ca-2") {
		t.Fatalf("patches = %d, annotations %v", w.patches, w.get().Annotations)
	}
}

func TestWebhookRefreshWaitRestartsOnASecondWrite(t *testing.T) {
	t.Parallel()
	w := newWebhookRig(t, "ca-1", nil)
	w.reconcile()
	w.now = w.now.Add(caBundleSettle - time.Second)
	w.setCA("ca-2")
	if res := w.reconcile(); res.RequeueAfter != caBundleSettle {
		t.Fatalf("requeue %v, want the whole wait again", res.RequeueAfter)
	}
	w.now = w.now.Add(time.Second)
	w.reconcile()
	if w.patches != 0 {
		t.Fatalf("patches = %d before the second CA settled", w.patches)
	}
	w.now = w.now.Add(caBundleSettle)
	w.reconcile()
	w.reconcile()
	if w.patches != 1 || w.get().Annotations[CABundleSeenAnnotation] != hashOf("ca-2") {
		t.Fatalf("patches = %d, annotations %v", w.patches, w.get().Annotations)
	}
}
