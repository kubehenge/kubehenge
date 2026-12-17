package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type poolAutoscaling struct {
	Min int32 `json:"min"`
	Max int32 `json:"max"`
}

const autoscalingCounts = "autoscaling: minimum 0 or more, maximum 1 to 100 and not below the minimum"

func (a *poolAutoscaling) valid() bool {
	return a.Min >= 0 && a.Max >= 1 && a.Min <= a.Max && a.Max <= provisioner.MaxAutoscaledWorkers
}

func autoscalingOf(annotations map[string]string) *poolAutoscaling {
	lo, hasLo := annotations[provisioner.AutoscalerMinAnnotation]
	hi, hasHi := annotations[provisioner.AutoscalerMaxAnnotation]
	if !hasLo || !hasHi {
		return nil
	}
	least, err1 := strconv.ParseInt(lo, 10, 32)
	most, err2 := strconv.ParseInt(hi, 10, 32)
	if err1 != nil || err2 != nil {
		return nil
	}
	return &poolAutoscaling{Min: int32(least), Max: int32(most)}
}

func setAutoscaling(md *clusterv1.MachineDeploymentTopology, a *poolAutoscaling, replicas int32) {
	if a == nil {
		delete(md.Metadata.Annotations, provisioner.AutoscalerMinAnnotation)
		delete(md.Metadata.Annotations, provisioner.AutoscalerMaxAnnotation)
		md.Replicas = &replicas
		return
	}
	if md.Metadata.Annotations == nil {
		md.Metadata.Annotations = map[string]string{}
	}
	md.Metadata.Annotations[provisioner.AutoscalerMinAnnotation] = strconv.Itoa(int(a.Min))
	md.Metadata.Annotations[provisioner.AutoscalerMaxAnnotation] = strconv.Itoa(int(a.Max))
	md.Replicas = nil
}

func applyAutoscaling(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, change map[string]*poolAutoscaling) (string, error) {
	for name, a := range change {
		if a != nil && !a.valid() {
			return autoscalingCounts + " in each pool", nil
		}
		var pool *clusterv1.MachineDeploymentTopology
		for i := range c.Spec.Topology.Workers.MachineDeployments {
			if md := &c.Spec.Topology.Workers.MachineDeployments[i]; md.Name == name {
				pool = md
			}
		}
		if pool == nil {
			return "the cluster has no worker pool " + name, nil
		}
		was := autoscalingOf(pool.Metadata.Annotations)
		if a == nil && was == nil {
			continue
		}
		replicas := int32(0)
		if a == nil {
			n, err := runningWorkers(ctx, kube, c, name)
			if err != nil {
				return "", err
			}
			replicas = min(max(n, was.Min), was.Max)
		}
		setAutoscaling(pool, a, replicas)
	}
	return "", nil
}

func isAutoscaled(c *clusterv1.Cluster, name string) bool {
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		if md := &c.Spec.Topology.Workers.MachineDeployments[i]; md.Name == name {
			return autoscalingOf(md.Metadata.Annotations) != nil
		}
	}
	return false
}

func runningWorkers(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, pool string) (int32, error) {
	var list clusterv1.MachineDeploymentList
	err := kube.List(ctx, &list, client.InNamespace(c.Namespace), client.MatchingLabels{
		clusterv1.ClusterNameLabel: c.Name, clusterv1.ClusterTopologyMachineDeploymentNameLabel: pool,
	})
	if err != nil {
		return 0, fmt.Errorf("reading the workers of pool %s: %w", pool, err)
	}
	n := int32(0)
	for i := range list.Items {
		if r := list.Items[i].Spec.Replicas; r != nil {
			n += *r
		}
	}
	return n, nil
}

func countAutoscaled(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, v *clusterView) error {
	for i := range v.WorkerPools {
		if p := &v.WorkerPools[i]; p.Autoscaling != nil {
			n, err := runningWorkers(ctx, kube, c, p.Name)
			if err != nil {
				return err
			}
			p.Replicas = n
		}
	}
	return nil
}

const autoscalerVariable = provisioner.AutoscalerVariable

func placesAutoscalerInside(raw json.RawMessage) bool {
	var v struct {
		Placement string `json:"placement"`
	}
	return raw != nil && json.Unmarshal(raw, &v) == nil && v.Placement == provisioner.PlacementWorkload
}

func (s *Server) mayPlaceAutoscaler(w http.ResponseWriter, r *http.Request, u user, value, old json.RawMessage) bool {
	if !placesAutoscalerInside(value) || placesAutoscalerInside(old) {
		return true
	}
	return s.require(w, r, u, s.workloadPoolPath(), privSee)
}
