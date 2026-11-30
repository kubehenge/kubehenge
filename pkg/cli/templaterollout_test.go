package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

func TestTemplateRolloutAsksTheClustersOnTheLineAndRefusesWhileOneIsBusy(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := errors.Join(clusterv1.AddToScheme(scheme), corev1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	tpl, err := templates.Plan(&templates.Request{Distribution: templates.RKE2})
	if err != nil {
		t.Fatal(err)
	}
	made := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Minute)
	builds, err := provisioner.NodeImageBuilds{templates.LineKey(tpl.Tags): {made.Add(-240 * time.Hour), made}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	class := &clusterv1.ClusterClass{}
	class.Namespace, class.Name = "kubehenge-system", "kubehenge-rke2"
	class.Annotations = map[string]string{provisioner.NodeImageBuildsAnnotation: builds}
	zero := int32(0)
	c := &clusterv1.Cluster{
		Namespace: "default", Name: "one",
		Spec: clusterv1.ClusterSpec{Topology: clusterv1.Topology{
			ClassRef: clusterv1.ClusterClassRef{Name: "kubehenge-rke2", Namespace: "kubehenge-system"},
			Version:  "v1.36.5+rke2r1",
		}},
		Status: clusterv1.ClusterStatus{
			Conditions: []metav1.Condition{
				{Type: clusterv1.AvailableCondition, Status: metav1.ConditionTrue},
				{Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionTrue},
			},
			ControlPlane: &clusterv1.ClusterControlPlaneStatus{DesiredReplicas: &zero, UpToDateReplicas: &zero},
		},
	}
	c.Annotations = map[string]string{provisioner.NodeImageAnnotation: made.Add(-240 * time.Hour).Format(time.RFC3339)}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(class, c).Build()
	tag := templates.BuildTag(made)
	var out bytes.Buffer
	if err = rollOut(context.Background(), kube, &out, "kubehenge-system", &tpl, tag); err != nil || !strings.Contains(out.String(), "default/one") {
		t.Fatalf("rolled out: %v, %q", err, out.String())
	}
	got := &clusterv1.Cluster{}
	if err = kube.Get(context.Background(), client.ObjectKeyFromObject(c), got); err != nil || got.Annotations[provisioner.NodeImageRolloutAnnotation] != tag {
		t.Fatalf("annotations = %v, %v", got.Annotations, err)
	}

	one := int32(1)
	got.Status.ControlPlane.DesiredReplicas = &one
	delete(got.Annotations, provisioner.NodeImageRolloutAnnotation)
	if err = kube.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	err = rollOut(context.Background(), kube, &out, "kubehenge-system", &tpl, tag)
	if err == nil || !strings.Contains(err.Error(), "default/one busy") {
		t.Fatalf("busy: %v", err)
	}
}
