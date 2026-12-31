package provisioner

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// RKE2UnitsAnnotation on a Machine says its node starts RKE2 again after a reboot.
const RKE2UnitsAnnotation = "kubehenge.dev/rke2-units"

const (
	rke2UnitsEvery     = time.Minute
	rke2UnitsFirstWait = time.Minute
	rke2UnitsBackoff   = 2
	rke2UnitsMaxWait   = 15 * time.Minute
)

//go:embed rke2units.sh
var rke2UnitsScript string

// RKE2Units repairs, once per machine, the RKE2 nodes that do not start RKE2 after a reboot.
type RKE2Units struct {
	Client         client.Client
	Reader         client.Reader
	ClassNamespace string
	Guests         Guests
	Now            func() time.Time

	waits map[types.UID]rke2UnitsWait
}

type rke2UnitsWait struct {
	until time.Time
	wait  time.Duration
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (*RKE2Units) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (r *RKE2Units) Start(ctx context.Context) error {
	return every(ctx, rke2UnitsEvery, r.look)
}

func (r *RKE2Units) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *RKE2Units) look(ctx context.Context) {
	log := ctrl.LoggerFrom(ctx).WithName("rke2-units")
	var clusters clusterv1.ClusterList
	if err := r.Client.List(ctx, &clusters); err != nil {
		log.Error(err, "listing clusters")
		return
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !Owns(c, r.ClassNamespace) || distributionOf(c) != templates.RKE2 || leftAlone(c) {
			continue
		}
		machines, err := clusterMachines(ctx, r.Client, c)
		if err != nil {
			logFailure(log, err, "repairing the RKE2 units", "cluster", c.Namespace+"/"+c.Name)
			continue
		}
		for j := range machines {
			m := &machines[j]
			err := r.machine(ctx, client.ObjectKeyFromObject(c), m)
			switch {
			case err == nil || ctx.Err() != nil:
			case pve.GuestAgentDown(err):
				log.Info("repairing the RKE2 units: looking again", "machine", m.Namespace+"/"+m.Name, "reason", err.Error())
			default:
				logFailure(log, err, "repairing the RKE2 units", "machine", m.Namespace+"/"+m.Name)
			}
		}
	}
}

// leftAlone tells whether nothing may be run on the cluster's machines for now.
func leftAlone(c *clusterv1.Cluster) bool {
	return !c.DeletionTimestamp.IsZero() || paused(c) || RestoreInProgress(c)
}

func (r *RKE2Units) machine(ctx context.Context, cluster client.ObjectKey, m *clusterv1.Machine) error {
	_, annotated := m.Annotations[clusterv1.PausedAnnotation]
	// Without a node the machine is still being set up, which masks one of the two units.
	if m.Annotations[RKE2UnitsAnnotation] != "" || annotated || m.Status.NodeRef.Name == "" || r.now().Before(r.waits[m.UID].until) {
		return nil
	}
	_, vmid, err := proxmoxMachineOf(ctx, r.Client, m)
	if err != nil || vmid == 0 {
		return err
	}
	running, err := r.Guests.Running(ctx, vmid)
	if errors.Is(err, ErrVMNotListed) || (err == nil && !running) {
		r.later(m.UID)
		return nil
	}
	if err != nil {
		r.later(m.UID)
		return fmt.Errorf("VM %d: %w", vmid, err)
	}
	// Read again: the machines before this one may have taken minutes.
	var c clusterv1.Cluster
	if err := r.Reader.Get(ctx, cluster, &c); err != nil {
		return client.IgnoreNotFound(err) //nolint:wrapcheck // the API server's own error
	}
	if leftAlone(&c) {
		return nil
	}
	if _, err := r.Guests.Run(ctx, vmid, rke2UnitsScript, guestCheckTimeout); err != nil {
		r.later(m.UID)
		return err //nolint:wrapcheck // names the VM
	}
	delete(r.waits, m.UID)
	before := client.MergeFrom(m.DeepCopy())
	if m.Annotations == nil {
		m.Annotations = map[string]string{}
	}
	m.Annotations[RKE2UnitsAnnotation] = "done"
	return client.IgnoreNotFound(r.Client.Patch(ctx, m, before)) //nolint:wrapcheck // the API server's own error
}

// later has the machine wait, twice as long each time.
func (r *RKE2Units) later(uid types.UID) {
	wait := min(max(rke2UnitsBackoff*r.waits[uid].wait, rke2UnitsFirstWait), rke2UnitsMaxWait)
	if r.waits == nil {
		r.waits = map[types.UID]rke2UnitsWait{}
	}
	r.waits[uid] = rke2UnitsWait{until: r.now().Add(wait), wait: wait}
}
