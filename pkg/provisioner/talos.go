package provisioner

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	TalosVersionVariable     = "talosVersion"
	TalosImageAnnotation     = "kubehenge.dev/talos-image"
	TalosUpgradingAnnotation = "kubehenge.dev/talos-upgrading"
	TalosUpgradedAnnotation  = "kubehenge.dev/talos-upgraded"
	TalosWaitingAnnotation   = "kubehenge.dev/talos-waiting"
	TalosHeldSinceAnnotation = "kubehenge.dev/talos-held-since"
)

func isTalos(c *clusterv1.Cluster) bool {
	return distributionOf(c) == templates.Talos
}

func TalosVersion(c *clusterv1.Cluster) (string, error) {
	v, set, err := optionalVariable[string](c, TalosVersionVariable)
	if err != nil {
		return "", err
	}
	if !set || v == "" {
		return "", fmt.Errorf("cluster %s/%s: no %s", c.Namespace, c.Name, TalosVersionVariable)
	}
	return v, nil
}

func TalosImage(c *clusterv1.Cluster) (string, error) {
	if v, ok := c.Annotations[TalosImageAnnotation]; ok {
		return v, nil
	}
	return TalosVersion(c)
}

func TalosLine(version string) ([]string, error) {
	t, err := templates.Plan(&templates.Request{Distribution: templates.Talos, TalosVersion: version})
	if err != nil {
		return nil, fmt.Errorf("planning the Talos %s template: %w", version, err)
	}
	return t.Tags, nil
}

func ClassTalosTemplates(class *clusterv1.ClusterClass) []string {
	recorded := class.Annotations[TalosTemplatesAnnotation]
	if recorded == "" {
		return nil
	}
	return strings.Split(recorded, ",")
}

func checkTalos(old, c *clusterv1.Cluster) error {
	if !isTalos(c) {
		return nil
	}
	talos, err := TalosVersion(c)
	if err != nil {
		return err
	}
	var was string
	if old != nil && isTalos(old) {
		if was, err = TalosVersion(old); err != nil {
			return err
		}
	}
	if old != nil && was == talos && old.Spec.Topology.Version == c.Spec.Topology.Version {
		return nil
	}
	if err = templates.TalosRunsKubernetes(talos, c.Spec.Topology.Version); err != nil {
		return err //nolint:wrapcheck // as above
	}
	if was != talos {
		if pins := DefaultReleasePins(); !pins.pinned(talos) {
			return pins.refusal(talosRelease, talos)
		}
	}
	if was == "" || was == talos {
		return nil
	}
	if err = templates.TalosUpgrade(was, talos); err != nil {
		return err //nolint:wrapcheck // as above
	}
	if err = templates.TalosRunsKubernetes(was, c.Spec.Topology.Version); err != nil {
		return fmt.Errorf("the nodes still on %s while they upgrade: %w", was, err)
	}
	return nil
}

func (r *Reconciler) talosServesControlPlaneMetrics(ctx context.Context, c *clusterv1.Cluster) bool {
	workload, found, err := r.Remotes.get(ctx, c)
	if err != nil || !found {
		return false
	}
	for _, component := range []string{"kube-controller-manager", "kube-scheduler"} {
		var pods corev1.PodList
		if err := workload.client.List(ctx, &pods, client.InNamespace(metav1.NamespaceSystem), client.MatchingLabels{componentLabel: component}); err != nil {
			r.Remotes.forget(c)
			return false
		}
		if len(pods.Items) == 0 {
			return false
		}
		for i := range pods.Items {
			if servesOwnCertificate(&pods.Items[i]) {
				return false
			}
		}
	}
	return true
}

func servesOwnCertificate(p *corev1.Pod) bool {
	passed := func(arg string) bool { return strings.HasPrefix(arg, "--tls-cert-file=") }
	for i := range p.Spec.Containers {
		if slices.ContainsFunc(p.Spec.Containers[i].Command, passed) || slices.ContainsFunc(p.Spec.Containers[i].Args, passed) {
			return false
		}
	}
	return true
}

func (h *Hooks) talosImageReady(ctx context.Context, c *clusterv1.Cluster, class *clusterv1.ClusterClass) (string, int32, error) {
	image, err := TalosImage(c)
	if err != nil {
		return "", 0, err
	}
	if _, recorded := c.Annotations[TalosImageAnnotation]; !recorded && h.Client != nil {
		if err = h.setTalosImage(ctx, c, image); err != nil {
			return "", 0, err
		}
		return "recording the Talos release the cluster's machines boot first", 1, nil
	}
	at, err := classAt(ctx, h.Reader, class, c)
	if err != nil {
		return "", 0, err
	}
	if !slices.Contains(ClassTalosTemplates(at), image) {
		const templateWait = 10
		return fmt.Sprintf("waiting for a Talos %s template in the template pool. Build it on the Administration page or with kubehenge template create talos --talos-version %s", image, image), templateWait, nil
	}
	return "", 0, nil
}

func (h *Hooks) newestTalosImage(ctx context.Context, c *clusterv1.Cluster) (bool, error) {
	image, err := TalosImage(c)
	if err != nil {
		return false, err
	}
	talos, err := TalosVersion(c)
	if err != nil || image == talos {
		return false, err
	}
	class := &clusterv1.ClusterClass{}
	ref := c.Spec.Topology.ClassRef
	if err = h.Reader.Get(ctx, client.ObjectKey{Namespace: cmp.Or(ref.Namespace, c.Namespace), Name: ref.Name}, class); err != nil {
		return false, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	if class, err = classAt(ctx, h.Reader, class, c); err != nil {
		return false, err
	}
	if !slices.Contains(ClassTalosTemplates(class), talos) {
		return false, nil
	}
	return true, h.setTalosImage(ctx, c, talos)
}

func (h *Hooks) setTalosImage(ctx context.Context, c *clusterv1.Cluster, image string) error {
	if h.Client == nil {
		return nil
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, TalosImageAnnotation, image)
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := h.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("recording the Talos release the cluster's machines boot: %w", err)
	}
	return nil
}
