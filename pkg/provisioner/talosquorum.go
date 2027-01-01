package provisioner

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const TalosUpgradeWaitingAnnotation = "kubehenge.dev/talos-upgrade-waiting"

const (
	TalosQuorumSinceAnnotation  = "kubehenge.dev/talos-quorum-wait-since"
	TalosMachineSinceAnnotation = "kubehenge.dev/talos-machine-wait-since"
)

const talosQuorumTimeout = 30 * time.Second

func isControlPlane(m *clusterv1.Machine) bool {
	_, ok := m.Labels[clusterv1.MachineControlPlaneLabel]
	return ok
}

func (u *TalosUpgrader) quorumBlock(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine, target *clusterv1.Machine) (string, error) {
	if !isControlPlane(target) {
		return "", nil
	}
	var others []*clusterv1.Machine
	total := 0
	for i := range machines {
		m := &machines[i]
		if !isControlPlane(m) || !m.DeletionTimestamp.IsZero() {
			continue
		}
		total++
		if m.Name != target.Name {
			others = append(others, m)
		}
	}
	if len(others) == 0 {
		return "", nil
	}
	raw, err := readTalosconfig(ctx, u.Reader, c.Namespace, c.Name)
	if err != nil {
		return "", err
	}
	var reasons []string
	var listed []EtcdListed
	healthy := map[uint64]bool{}
	for _, o := range others {
		member, list, err := u.readEtcd(ctx, raw, o)
		switch {
		case err != nil:
			reasons = append(reasons, fmt.Sprintf("etcd on %s cannot be read: %v", o.Name, err))
			continue
		case member.Learner:
			reasons = append(reasons, fmt.Sprintf("etcd member %s is still joining as a learner", o.Name))
		case member.Alarmed():
			reasons = append(reasons, fmt.Sprintf("etcd member %s refuses writes, its database is full", o.Name))
		case len(member.Errors) > 0:
			reasons = append(reasons, fmt.Sprintf("etcd member %s is unhealthy: %s", o.Name, strings.Join(member.Errors, ", ")))
		default:
			healthy[member.ID] = true
		}
		if listed == nil {
			listed = list
		}
	}
	return strings.Join(append(reasons, unaccounted(listed, healthy, target, total)...), "; "), nil
}

func unaccounted(listed []EtcdListed, healthy map[uint64]bool, target *clusterv1.Machine, total int) []string {
	var reasons []string
	voters := 0
	for _, l := range listed {
		if l.Learner {
			reasons = append(reasons, fmt.Sprintf("etcd member %s is a learner", l.Name))
			continue
		}
		voters++
		if !healthy[l.ID] && l.Name != target.Name && l.Name != target.Status.NodeRef.Name {
			reasons = append(reasons, fmt.Sprintf("etcd member %s is not healthy", l.Name))
		}
	}
	if listed != nil && voters < total {
		reasons = append(reasons, fmt.Sprintf("etcd has %d voting members for %d control planes", voters, total))
	}
	return reasons
}

func (u *TalosUpgrader) readEtcd(ctx context.Context, raw []byte, m *clusterv1.Machine) (EtcdMember, []EtcdListed, error) {
	ctx, cancel := context.WithTimeout(ctx, talosQuorumTimeout)
	defer cancel()
	node, err := u.Dial(ctx, raw, machineAddress(m))
	if err != nil {
		return EtcdMember{}, nil, err
	}
	defer func() { _ = node.Close() }()
	member, err := node.EtcdMember(ctx)
	if err != nil {
		return EtcdMember{}, nil, fmt.Errorf("reading the etcd member: %w", err)
	}
	list, err := node.EtcdMembers(ctx)
	if err != nil {
		return EtcdMember{}, nil, fmt.Errorf("reading the etcd member list: %w", err)
	}
	return member, list, nil
}

func (u *TalosUpgrader) stillHoldsQuorum(ctx context.Context, c *clusterv1.Cluster, s *talosStep) (bool, error) {
	machines, err := u.machines(ctx, c)
	if err != nil {
		return true, err
	}
	m := nodeMachine(machines, s.node)
	if m == nil {
		return false, nil
	}
	fresh := &clusterv1.Cluster{}
	if err := u.Client.Get(ctx, client.ObjectKeyFromObject(c), fresh); err != nil {
		return true, fmt.Errorf("reading cluster %s/%s: %w", c.Namespace, c.Name, err)
	}
	return u.holdForQuorum(ctx, fresh, machines, m, &s.talosProgress)
}

func (u *TalosUpgrader) waitStart(c *clusterv1.Cluster, annotation, subject string) (time.Time, bool) {
	if name, stamp, ok := strings.Cut(c.Annotations[annotation], " "); ok && name == subject {
		if t, err := time.Parse(time.RFC3339, stamp); err == nil {
			return t, false
		}
	}
	return u.Now(), true
}

func sinceValue(subject string, since time.Time) string {
	return subject + " " + since.UTC().Format(time.RFC3339)
}

func (u *TalosUpgrader) holdForQuorum(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine, m *clusterv1.Machine, p *talosProgress) (bool, error) {
	reason, err := u.quorumBlock(ctx, c, machines, m)
	if err != nil {
		return true, err
	}
	waiting, noted := c.Annotations[TalosUpgradeWaitingAnnotation]
	_, started := c.Annotations[TalosQuorumSinceAnnotation]
	if reason == "" {
		if noted || started {
			return false, u.annotate(ctx, c, map[string]any{TalosUpgradeWaitingAnnotation: nil, TalosQuorumSinceAnnotation: nil})
		}
		return false, nil
	}
	since, fresh := u.waitStart(c, TalosQuorumSinceAnnotation, m.Name)
	if !u.Now().Before(since.Add(talosQuorumWait)) {
		return true, u.fail(ctx, c, p, fmt.Errorf("etcd did not let the node reboot within %s: %s", talosQuorumWait, reason))
	}
	note := fmt.Sprintf("node %s has waited since %s: %s", m.Name, since.UTC().Format(time.RFC3339), reason)
	if note != waiting || fresh {
		if note != waiting {
			u.eventf(c, corev1.EventTypeWarning, "TalosUpgradeWaiting", "the upgrade of node %s waits for etcd: %s", m.Name, reason)
		}
		patch := map[string]any{TalosUpgradeWaitingAnnotation: note, TalosQuorumSinceAnnotation: sinceValue(m.Name, since)}
		if err := u.annotate(ctx, c, patch); err != nil {
			return true, err
		}
	}
	return true, nil
}
