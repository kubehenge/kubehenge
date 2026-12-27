package ui

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestCreateFromSpecInANewNamespaceRestoresItsSecrets(t *testing.T) {
	t.Parallel()
	h, _, _, spec := rebuilt(t, func(*clusterv1.Cluster) {})
	if err := h.kube.Create(t.Context(), namespacesConfigMap()); err != nil {
		t.Fatal(err)
	}
	answerNamespaceRequests(t, h)
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("no watch client")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, secret := obj.(*corev1.Secret); secret && obj.GetNamespace() != "default" {
				key := client.ObjectKey{Namespace: obj.GetNamespace(), Name: provisioner.InterfaceClusterRole}
				if err := c.Get(ctx, key, &rbacv1.RoleBinding{}); err != nil {
					return apierrors.NewForbidden(corev1.Resource("secrets"), obj.GetName(), errors.New("no role here"))
				}
			}
			return c.Create(ctx, obj, opts...)
		},
	}))
	admin := h.browser()
	admin.signIn("admin@pve")
	rec := admin.do("POST", "/api/cluster-specs", specRequest(t, strings.ReplaceAll(spec, "namespace: default", "namespace: team-c")))
	expect(t, rec, http.StatusCreated)
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-c", Name: "web-ca"}, &corev1.Secret{}); err != nil {
		t.Errorf("web-ca: %v, answer %s", err, rec.Body)
	}
}

func TestCreateFromSpecCountsTheSecretsOfTheFile(t *testing.T) {
	t.Parallel()
	h, dev, _, spec := rebuilt(t, func(c *clusterv1.Cluster) {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
			override(provisioner.NodeCustomisationVariable, `{"files":[{"path":"/etc/x","secret":{"name":"web-ca","key":"tls.crt"}}]}`))
	})
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{Name: provisioner.NodeCustomisationVariable})
	if err := h.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("no watch client")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if cluster, is := obj.(*clusterv1.Cluster); is {
				dry := len((&client.CreateOptions{}).ApplyOptions(opts).DryRun) > 0
				asked := admission.NewContextWithRequest(ctx, admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{DryRun: &dry}})
				if err := provisioner.ValidateNodeCustomisation(asked, c, nil, cluster); err != nil {
					return err //nolint:wrapcheck // the webhook's answer
				}
			}
			return c.Create(ctx, obj, opts...)
		},
	}))
	for _, query := range []string{"?dryRun=All", ""} {
		rec := dev.do("POST", "/api/cluster-specs"+query, specRequest(t, spec))
		want := http.StatusCreated
		if query != "" {
			want = http.StatusOK
		}
		expect(t, rec, want)
		if strings.Contains(rec.Body.String(), provisioner.BroughtSecretsAnnotation) {
			t.Errorf("the answer shows the mark: %s", rec.Body)
		}
	}
}
