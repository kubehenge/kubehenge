package provisioner

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// A mesh error is returned, and the cluster's later steps still run.
func TestAfterTheRestRunsLaterStepsAfterAMeshError(t *testing.T) {
	t.Parallel()
	broken := &corev1.Secret{
		Namespace: "team-a", Name: meshCASecret, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{corev1.TLSCertKey: []byte("no"), corev1.TLSPrivateKeyKey: []byte("no")},
	}
	var calls []string
	m := newMeshRig(t, meshedA(), &interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		calls = append(calls, key.Name)
		return c.Get(ctx, key, obj, opts...)
	}}, broken)
	_, err := m.r.afterTheRest(context.Background(), m.current(t), meshOn, "")
	if err == nil || !strings.Contains(err.Error(), "reading the Cluster Mesh CA") {
		t.Errorf("the mesh error was not returned: %v", err)
	}
	if !slices.Contains(calls, "a-argocd") {
		t.Errorf("the GitOps step did not run after the mesh error: %v", calls)
	}
}

// Switched off while the workload cluster cannot be reached, the mark stays so that the cleanup is
// still done once it can.
func TestMeshClusterSwitchedOffUnreachedKeepsTheMark(t *testing.T) {
	t.Parallel()
	marked := meshedA()
	marked.Annotations[meshWrittenAnnotation] = "true"
	m := newMeshRig(t, marked, nil)
	m.r.Remotes = &Remotes{Reader: m.kube}
	if !m.mesh(t, &Addons{}) {
		t.Error("did not wait for the workload cluster")
	}
	if _, ok := m.current(t).Annotations[meshWrittenAnnotation]; !ok {
		t.Error("the mark went before anything was removed")
	}
}

func TestDropMeshCAKeepsItWhileAClusterHasTheMeshOn(t *testing.T) {
	t.Parallel()
	ca := &corev1.Secret{Namespace: "team-a", Name: meshCASecret}
	for name, tc := range map[string]struct {
		mesh string
		gone bool
	}{
		"one has it on":  {`{"enabled":true}`, false},
		"none has it on": {`{"enabled":false}`, true},
	} {
		r, kube := newReconciler(t, &fakeCloud{}, meshCluster("a", 1, "", "", tc.mesh), ca.DeepCopy())
		if err := r.dropMeshCA(context.Background(), "team-a"); err != nil {
			t.Fatal(err)
		}
		err := kube.Get(context.Background(), client.ObjectKeyFromObject(ca), &corev1.Secret{})
		if apierrors.IsNotFound(err) != tc.gone {
			t.Errorf("%s: CA lookup: %v, want gone %v", name, err, tc.gone)
		}
	}
}

func TestValidateCiliumClusterIDFree(t *testing.T) {
	t.Parallel()
	_, kube := newReconciler(t, &fakeCloud{}, meshCluster("a", 1, "", "", ""), meshCluster("b", 0, "", "", ""))
	v := &ClusterValidator{Hooks: &Hooks{Reader: kube}}
	taken := meshCluster("new", 1, "", "", "")
	free := meshCluster("new", 2, "", "", "")
	added := meshCluster("b", 1, "", "", "")
	if err := v.validateCiliumClusterIDFree(context.Background(), nil, taken).ToAggregate(); err == nil || !strings.Contains(err.Error(), "cluster a already has Cilium cluster id 1") {
		t.Errorf("a create with a taken id: %v", err)
	}
	if err := v.validateCiliumClusterIDFree(context.Background(), nil, free).ToAggregate(); err != nil {
		t.Errorf("a create with a free id: %v", err)
	}
	if err := v.validateCiliumClusterIDFree(context.Background(), meshCluster("b", 0, "", "", ""), added).ToAggregate(); err == nil {
		t.Error("an added taken id was accepted")
	}
	if err := v.validateCiliumClusterIDFree(context.Background(), meshCluster("a", 1, "", "", ""), meshCluster("a", 1, "", "", "")).ToAggregate(); err != nil {
		t.Errorf("an unchanged id: %v", err)
	}
}

func TestGitOpsCredentialOfMapsTheSecretToItsCluster(t *testing.T) {
	t.Parallel()
	s := &corev1.Secret{Namespace: "team-a", Name: CredentialName("a", gitOpsPurpose)}
	s.Labels = map[string]string{CredentialLabel: gitOpsPurpose, CredentialClusterLabel: "a"}
	got := gitOpsCredentialOf(context.Background(), s)
	if len(got) != 1 || got[0].Namespace != "team-a" || got[0].Name != "a" {
		t.Errorf("requests: %v", got)
	}
	s.Labels[CredentialLabel] = "backup"
	if got := gitOpsCredentialOf(context.Background(), s); len(got) != 0 {
		t.Errorf("another purpose's Secret maps to %v", got)
	}
}

func TestMissingGitOpsTokenNamesItsSecret(t *testing.T) {
	t.Parallel()
	a := meshedA()
	r, _ := newReconciler(t, &fakeCloud{}, a)
	_, missing, err := r.repositoryAuth(context.Background(), a, &GitOps{Auth: gitAuthToken}, &gitOpsState{})
	if err != nil || !strings.Contains(missing, "Secret a.gitops") {
		t.Errorf("missing %q, %v", missing, err)
	}
}
