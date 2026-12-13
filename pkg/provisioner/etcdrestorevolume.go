package provisioner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// WorkloadClients reaches the workload clusters' API servers. found is false until Cluster API has
// made a cluster's kubeconfig.
type WorkloadClients interface {
	Client(ctx context.Context, cluster *clusterv1.Cluster) (client.Client, bool, error)
	// Attach streams stdin to a container of a pod, through the cluster's API server.
	Attach(ctx context.Context, cluster *clusterv1.Cluster, namespace, pod, container string, stdin io.Reader) error
}

// A snapshot on the backup volume reaches a kubeadm, RKE2 or k3s node through the cluster's own API
// server, the way the controller pulls its snapshots: nothing on the management cluster opens to the
// workload network. The controller starts a pod of Kubehenge's image on the node, attaches to its
// stdin and streams the snapshot, encrypted for this restore, into a file the node's restore reads.
// etcd's images hold no shell, so the snapshot cannot go in through etcd's own pods.
const (
	receiverContainer = "receive"
	receiverLabel     = "app.kubernetes.io/name"
	receiverApp       = "kubehenge-restore"
	// receiverSpace is how many times the snapshot's size the node needs free: the received copy, the
	// decrypted one and the restored data directory, which share the node's disk.
	receiverSpace = 3
	// receiverStart bounds the wait for the pod to start, its image pull included.
	receiverStart = 5 * time.Minute
)

// receiverPoll is how often the controller looks at the receiving pod.
var receiverPoll = 2 * time.Second

// errVolumeUnreached refuses a kubeadm, RKE2 or k3s restore from the volume where the controller
// reaches no workload API server, or has no image to receive the snapshot with.
var errVolumeUnreached = errors.New("the controller reaches no workload API server, through which a snapshot on the backup volume gets to the node. Download it and restore by hand")

// ErrHandOverAPIDown says why a kubeadm, RKE2 or k3s restore from the volume cannot start: the
// cluster's API server, the snapshot's way to the node, does not answer.
var ErrHandOverAPIDown = errors.New("the cluster's API server does not answer, and a snapshot on the backup volume reaches the node only through it. Download the snapshot and restore by hand, or restore from a bucket target")

// EtcdAloneCondition on a Cluster says that etcd runs on one control-plane node alone and the other
// control planes are stopped, after a restore from the backup volume failed past resetting etcd to
// that node. Restoring again from the snapshot finishes the restore.
const (
	EtcdAloneCondition = "EtcdOnOneNode"
	EtcdAloneReason    = "RestoreFailedAfterReset"
)

// answers tells whether the cluster's API server answers on its address, for at most
// resetAnswerTimeout.
func (run *restoreRun) answers(ctx context.Context) bool {
	if run.r.APIs == nil {
		return false
	}
	actx, cancel := context.WithTimeout(ctx, resetAnswerTimeout)
	defer cancel()
	return run.r.APIs.Ready(actx, run.cluster) == nil
}

// handOverAlone gets the checked snapshot to the first node of a cluster whose API server does not
// answer, most often one that lost its quorum, through which alone the snapshot reaches the node.
// It stops every control-plane node, resets etcd on the first to a cluster of that node alone,
// which keeps the node's own data, and starts it, so its API server answers. Then it streams the
// snapshot in, for the restore to replace that data. The reset is the point of no return: from then
// on a failure keeps the other control planes stopped (keepAlone).
func (run *restoreRun) handOverAlone(ctx context.Context, password string, staged checkedSnapshot) error {
	if err := run.stop(ctx); err != nil {
		return err
	}
	run.status.Alone = true
	if err := run.save(ctx); err != nil {
		return err
	}
	if err := run.on(ctx, run.nodes[0], "resetting etcd to this node alone", run.scripts.Reset); err != nil {
		return err
	}
	if err := run.on(ctx, run.nodes[0], "starting the control plane alone", run.scripts.Start); err != nil {
		return err
	}
	if err := run.answer(ctx); err != nil {
		return err
	}
	return run.handOver(ctx, password, staged)
}

// keepAlone leaves etcd on the first node alone after a failure past its reset. The first node's
// control plane starts again. The others stay stopped, and held so that a reboot does not start
// them, since their etcd members from before would make a cluster of their own beside it. A
// condition on the cluster says so.
func (run *restoreRun) keepAlone(ctx context.Context) []error {
	errs := []error{run.on(ctx, run.nodes[0], "starting the control plane alone", run.scripts.StartNoWait)}
	for _, n := range run.nodes[1:] {
		errs = append(errs, run.on(ctx, n, "keeping the control plane stopped", run.scripts.Hold))
	}
	run.status.Replaced = nil
	state := fmt.Sprintf("etcd runs on %s alone, and the other control planes are stopped. Restore again from the snapshot", run.status.Machine)
	cond := &metav1.Condition{Type: EtcdAloneCondition, Status: metav1.ConditionTrue, Reason: EtcdAloneReason, Message: state}
	if _, err := setClusterCondition(ctx, run.r.Client, run.r.Reader, run.key, EtcdAloneCondition, cond); err != nil {
		errs = append(errs, err)
	}
	return append(errs, errors.New(state))
}

// handOver streams the checked snapshot, encrypted with password, to the first node, and has the
// node check and decrypt it. The pod and the file go afterwards, whatever happened. readSnapshot
// has made sure of the workload clients and the receiver's image.
func (run *restoreRun) handOver(ctx context.Context, password string, staged checkedSnapshot) error {
	workload, found, err := run.r.Workloads.Client(ctx, run.cluster)
	if err != nil {
		return fmt.Errorf("reaching the cluster's API server: %w", err)
	}
	if !found {
		return ErrHandOverAPIDown
	}
	raw := make([]byte, restoreObjectID)
	if _, err = rand.Read(raw); err != nil {
		return fmt.Errorf("naming the hand-over: %w", err)
	}
	id := hex.EncodeToString(raw)
	file := RestoreWorkDir + "/received-" + id + ".enc"
	pod := receiverPod(id, run.nodes[0].Node, run.r.ReceiverImage, file, receiverSpace*run.snapshot.Size)
	if err = workload.Create(ctx, pod); err != nil {
		return fmt.Errorf("%w: %w", ErrHandOverAPIDown, err)
	}
	defer func() {
		after := context.WithoutCancel(ctx)
		_ = workload.Delete(after, pod)
		_ = run.on(after, run.nodes[0], "removing the received snapshot", "rm -f -- "+shellQuote(file))
	}()
	if err = run.receive(ctx, workload, pod, password, staged); err != nil {
		return err
	}
	return run.on(ctx, run.nodes[0], "decrypting the snapshot", receivedScriptFor(file, password, staged.sum))
}

// receive starts the stream once the pod runs, and waits for the pod to check it.
func (run *restoreRun) receive(ctx context.Context, workload client.Client, pod *corev1.Pod, password string, staged checkedSnapshot) error {
	started, err := waitForPod(ctx, workload, pod, func(p *corev1.Pod) bool {
		return p.Status.Phase != corev1.PodPending
	})
	if err != nil {
		return err
	}
	if started.Status.Phase != corev1.PodRunning {
		return receiverRefusal(started)
	}
	plain, err := os.Open(staged.path)
	if err != nil {
		return fmt.Errorf("reading the snapshot: %w", err)
	}
	defer func() { _ = plain.Close() }()
	sealed, err := opensslSeal(plain, password)
	if err != nil {
		return err
	}
	r, w := io.Pipe()
	go func() { w.CloseWithError(SendEtcdSnapshot(w, sealed)) }()
	attachErr := run.r.Workloads.Attach(ctx, run.cluster, pod.Namespace, pod.Name, receiverContainer, r)
	_ = r.Close()
	ended, err := waitForPod(ctx, workload, pod, func(p *corev1.Pod) bool {
		return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
	})
	switch {
	case err != nil && attachErr != nil:
		return fmt.Errorf("streaming the snapshot to %s: %w", run.nodes[0].Machine, attachErr)
	case err != nil:
		return err
	case ended.Status.Phase != corev1.PodSucceeded:
		return receiverRefusal(ended)
	}
	return nil
}

// receiverRefusal is why the receiving pod failed, in its own words where it left them.
func receiverRefusal(p *corev1.Pod) error {
	for i := range p.Status.ContainerStatuses {
		if t := p.Status.ContainerStatuses[i].State.Terminated; t != nil && t.Message != "" {
			return fmt.Errorf("receiving the snapshot on node %s: %s", p.Spec.NodeName, t.Message)
		}
	}
	return fmt.Errorf("receiving the snapshot on node %s: the pod ended %s", p.Spec.NodeName, p.Status.Phase)
}

// waitForPod reads the pod until done says so, for at most receiverStart.
func waitForPod(ctx context.Context, workload client.Client, pod *corev1.Pod, done func(*corev1.Pod) bool) (*corev1.Pod, error) {
	ctx, cancel := context.WithTimeout(ctx, receiverStart)
	defer cancel()
	for {
		p := &corev1.Pod{}
		if err := workload.Get(ctx, client.ObjectKeyFromObject(pod), p); err != nil {
			return nil, fmt.Errorf("reading the receiving pod: %w", err)
		}
		if done(p) {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the pod receiving the snapshot on node %s did not get going: %w", pod.Spec.NodeName, ctx.Err())
		case <-time.After(receiverPoll):
		}
	}
}

// receiverPod runs `kubehenge etcd-snapshot receive` on node, writing to file in RestoreWorkDir.
func receiverPod(id, node, image, file string, need int64) *corev1.Pod {
	return &corev1.Pod{
		Namespace: metav1.NamespaceSystem, Name: "kubehenge-restore-" + id,
		Labels: map[string]string{receiverLabel: receiverApp},
		Spec: corev1.PodSpec{
			NodeName:                     node,
			RestartPolicy:                corev1.RestartPolicyNever,
			AutomountServiceAccountToken: new(false),
			Tolerations:                  []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			Containers: []corev1.Container{{
				Name: receiverContainer, Image: image,
				Args:                     []string{"etcd-snapshot", "receive", "--file", file, "--need", strconv.FormatInt(need, 10)},
				Stdin:                    true,
				StdinOnce:                true,
				TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
				SecurityContext: &corev1.SecurityContext{
					RunAsUser: new(int64(0)), ReadOnlyRootFilesystem: new(true), AllowPrivilegeEscalation: new(false),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					// It writes the host's RestoreWorkDir, which SELinux keeps a confined container from.
					SELinuxOptions: hostSELinux(),
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "restore", MountPath: RestoreWorkDir}},
			}},
			Volumes: []corev1.Volume{{Name: "restore", HostPath: &corev1.HostPathVolumeSource{
				Path: RestoreWorkDir, Type: new(corev1.HostPathDirectoryOrCreate),
			}}},
		},
	}
}

// receivedScript decrypts the received snapshot and checks it as fetchScript does.
const receivedScript = `KUBEHENGE_PASSWORD="$password" openssl enc -d -aes-256-ctr -pbkdf2 -iter %d -md sha256 \
  -pass env:KUBEHENGE_PASSWORD -in "$received" -out "$work/snapshot.db"
rm -f "$received"
echo "$sha256  $work/snapshot.db" | sha256sum -c --quiet -
echo "received the snapshot through the API server: $(stat -c %%s "$work/snapshot.db") bytes"
`

func receivedScriptFor(file, password, sum string) string {
	return script(fmt.Sprintf(receivedScript, opensslIterations), "received", file, "password", password, "sha256", sum)
}

// dropReceivers deletes the receiving pods a restore the controller stopped in left on the
// cluster. The restore's own file on the node goes with the work directory.
func (run *restoreRun) dropReceivers(ctx context.Context) error {
	if run.r.Workloads == nil {
		return nil
	}
	workload, found, err := run.r.Workloads.Client(ctx, run.cluster)
	if err != nil || !found {
		ctrl.LoggerFrom(ctx).Info("not reaching the cluster's API server to remove the receiving pod", "error", err)
		return nil
	}
	err = workload.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace(metav1.NamespaceSystem), client.MatchingLabels{receiverLabel: receiverApp})
	if err != nil {
		return fmt.Errorf("removing the receiving pod: %w", err)
	}
	return nil
}
