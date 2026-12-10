package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// The restore's record that it paused the cluster is saved before the cluster is paused, so a
// restart between the two writes cannot leave the cluster paused for good.
func TestEtcdRestorePausesOnlyOnceItIsRecorded(t *testing.T) {
	t.Parallel()
	f := newRestoreFixture(t, nil)
	kube, ok := f.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the fixture's client cannot be wrapped")
	}
	paused := false
	f.r.Client = interceptor.NewClient(kube, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
		raw, err := p.Data(o)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), `"paused":true`) {
			paused = true
			stored := &clusterv1.Cluster{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(o), stored); err != nil {
				return err
			}
			if st, _ := EtcdRestoreStatusOf(stored); !st.Paused {
				t.Error("the cluster was paused before the restore recorded it")
			}
		}
		return c.Patch(ctx, o, p, opts...)
	}})
	f.reconcile()
	if !paused {
		t.Error("the cluster was never paused")
	}
}

// A restore the controller stopped in while it paused the cluster, between the two writes in
// either order, leaves the cluster unpaused.
func TestEtcdRestoreUnpausesAfterARestartWhilePausing(t *testing.T) {
	t.Parallel()
	for name, paused := range map[string]bool{"recorded, not paused": false, "recorded and paused": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRestoreFixture(t, func(c *clusterv1.Cluster) {
				if paused {
					c.Spec.Paused = new(true)
				}
				metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreStatusAnnotation, fmt.Sprintf(
					`{"snapshot":%q,"requestedAt":%q,"phase":"Preparing","started":%q,"paused":true}`,
					restoreSnapshot, restoreAsked.Format(time.RFC3339), restoreAsked.Format(time.RFC3339)))
			})
			f.reconcile()
			f.status()
		})
	}
}

func hexSum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// A Talos reset goes on with its copy of the kept node's etcd after the controller restarted, if the
// file is there and its checksum matches, and says so when it is not. Files of earlier processes
// go, and the one a restore still needs stays.
func TestTalosResetKeepsItsCopyAcrossARestart(t *testing.T) {
	t.Parallel()
	body := []byte("etcd of the kept node")
	for name, tc := range map[string]struct {
		sum  string
		fail bool
	}{"matching": {hexSum(body), false}, "changed": {hexSum([]byte("other")), true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var copyPath string
			f, talos := newTalosRestoreFixture(t, nil)
			copyPath = filepath.Join(f.r.ScratchDir, "kubehenge-etcd-kept.db")
			stray := []string{filepath.Join(f.r.ScratchDir, "kubehenge-etcd-old.db"), filepath.Join(f.r.ScratchDir, "etcd-snapshot-old.db")}
			for _, p := range append([]string{copyPath}, stray...) {
				if err := os.WriteFile(p, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c := f.cluster()
			c.Spec.Paused = new(true)
			metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreAnnotation,
				fmt.Sprintf(`{"machine":"web-cp-0","by":"root@pam","at":%q}`, restoreAsked.Format(time.RFC3339)))
			metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreStatusAnnotation, fmt.Sprintf(
				`{"reset":true,"requestedAt":%q,"phase":"Restoring","machine":"web-cp-0","started":%q,"paused":true,"ownCopy":%q,"ownSHA256":%q}`,
				restoreAsked.Format(time.RFC3339), restoreAsked.Format(time.RFC3339), copyPath, tc.sum))
			if err := f.kube.Update(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			f.reconcile()

			st := f.status()
			if tc.fail {
				if st.Phase != RestoreFailed || !strings.Contains(st.Message, "gone with a restart") {
					t.Errorf("status %+v", st)
				}
			} else {
				if st.Phase == RestoreFailed && strings.Contains(st.Message, "gone with a restart") {
					t.Errorf("status %+v", st)
				}
				if got := string(talos.uploaded["10.0.0.11"]); got != string(body) {
					t.Errorf("uploaded %q, want the copy", got)
				}
			}
			if left, _ := os.ReadDir(f.r.ScratchDir); len(left) != 0 {
				t.Errorf("left %v behind", left)
			}
		})
	}
}

// A restore the controller stopped in while it handed a snapshot over takes the receiving pod
// away.
func TestEtcdRestoreRecoveryRemovesTheReceivingPod(t *testing.T) {
	t.Parallel()
	f, _ := volumeRestoreFixture(t, templates.RKE2)
	w := newFakeWorkloads(t, nil)
	f.r.Workloads = w
	pod := receiverPod("ab", "pve1", receiverImage, RestoreWorkDir+"/received-ab.enc", 1)
	if err := w.kube.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	c := f.cluster()
	c.Spec.Paused = new(true)
	metav1.SetMetaDataAnnotation(&c.ObjectMeta, EtcdRestoreStatusAnnotation, fmt.Sprintf(
		`{"snapshot":%q,"requestedAt":%q,"phase":"Fetching","machine":"web-cp-0","started":%q,"paused":true}`,
		restoreSnapshot, restoreAsked.Format(time.RFC3339), restoreAsked.Format(time.RFC3339)))
	if err := f.kube.Update(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	left := &corev1.PodList{}
	if err := w.kube.List(context.Background(), left); err != nil || len(left.Items) != 0 {
		t.Errorf("pods left %v, %v", left.Items, err)
	}
}
