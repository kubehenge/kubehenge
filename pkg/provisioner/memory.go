package provisioner

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const NodesLackMemoryCondition = "NodesLackMemory"

const (
	bytesPerMiB              = 1 << 20
	memoryEntryMarginPercent = 10
)

func largestMachineMiB(c *clusterv1.Cluster, class *clusterv1.ClusterClass) (int64, error) {
	topology := &c.Spec.Topology
	_, most, err := nodeSize(c, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides)
	if err != nil {
		return 0, err
	}
	for i := range topology.Workers.MachineDeployments {
		_, memory, err := nodeSize(c, class, "workerMachine", topology.Workers.MachineDeployments[i].Variables.Overrides)
		if err != nil {
			return 0, err
		}
		most = max(most, memory)
	}
	return int64(most), nil
}

type roomOn struct {
	Nodes []string
	Need  int64
	Best  Node
}

func (r *roomOn) short(candidates []string) bool { return len(candidates) > 0 && len(r.Nodes) == 0 }

func withRoom(online []Node, candidates, current []string, need int64) roomOn {
	out := roomOn{Need: need}
	entry := need + need*memoryEntryMarginPercent/percent
	for _, name := range candidates {
		i := slices.IndexFunc(online, func(n Node) bool { return n.Name == name })
		if i < 0 {
			continue
		}
		n := online[i]
		if !n.MemoryKnown {
			out.Nodes = append(out.Nodes, name)
			continue
		}
		if n.FreeMiB > out.Best.FreeMiB || out.Best.Name == "" {
			out.Best = n
		}
		if n.FreeMiB >= need && (slices.Contains(current, name) || n.FreeMiB >= entry) {
			out.Nodes = append(out.Nodes, name)
		}
	}
	return out
}

func recordedNodes(c *clusterv1.Cluster) ([]string, bool) {
	value, ok := c.Annotations[OnlineNodesAnnotation]
	if !ok || value == "" {
		return nil, ok
	}
	return strings.Split(value, ","), true
}

func fitMemory(ctx context.Context, reader client.Reader, classNamespace string, c *clusterv1.Cluster, online []Node, hosts []string) ([]string, *roomOn) {
	if reader == nil {
		return hosts, nil
	}
	class := &clusterv1.ClusterClass{}
	key := client.ObjectKey{Namespace: classNamespace, Name: c.Spec.Topology.ClassRef.Name}
	if err := reader.Get(ctx, key, class); err != nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "reading the cluster's class for its machines' memory", "cluster", client.ObjectKeyFromObject(c))
		return hosts, nil
	}
	need, err := largestMachineMiB(c, class)
	if err != nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "sizing the cluster's machines", "cluster", client.ObjectKeyFromObject(c))
		return hosts, nil
	}
	recorded, tracked := recordedNodes(c)
	current := recorded
	if !tracked {
		current = hosts
	}
	room := withRoom(online, hosts, current, need)
	if !room.short(hosts) {
		return room.Nodes, nil
	}
	held := slices.DeleteFunc(slices.Clone(recorded), func(n string) bool { return !slices.Contains(hosts, n) })
	if !tracked || len(held) == 0 {
		return hosts, &room
	}
	return held, &room
}

func NeededGiB(mib int64) string {
	if mib%mebibytesPerGibibyte == 0 {
		return fmt.Sprintf("%d GiB", mib/mebibytesPerGibibyte)
	}
	const tenthsPerGiB = 10
	tenths := (mib*tenthsPerGiB + mebibytesPerGibibyte - 1) / mebibytesPerGibibyte
	return fmt.Sprintf("%d.%d GiB", tenths/tenthsPerGiB, tenths%tenthsPerGiB)
}

func (p *Placer) markShort(ctx context.Context, c *clusterv1.Cluster, room *roomOn) {
	var cond *metav1.Condition
	have := meta.FindStatusCondition(c.Status.Conditions, NodesLackMemoryCondition)
	if room != nil {
		cond = &metav1.Condition{
			Status: metav1.ConditionTrue, Reason: "NoRoom",
			Message: fmt.Sprintf("No Proxmox VE node this cluster may use has %s of free memory for its largest machine. The best, %s, has %d GiB",
				NeededGiB(room.Need), room.Best.Name, room.Best.FreeMiB/mebibytesPerGibibyte),
		}
		if have != nil && have.Message == cond.Message {
			return
		}
	} else if have == nil {
		return
	}
	if _, err := markCluster(ctx, p.Client, p.Client, client.ObjectKeyFromObject(c), NodesLackMemoryCondition, cond); err != nil && !apierrors.IsNotFound(err) && ctx.Err() == nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "recording the lack of memory", "cluster", client.ObjectKeyFromObject(c))
	}
}
