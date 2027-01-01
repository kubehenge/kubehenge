package provisioner

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const controlPlaneRole = "node-role.kubernetes.io/control-plane"

var controlPlaneTaint = corev1.Taint{Key: controlPlaneRole, Effect: corev1.TaintEffectNoSchedule}

const workerCheckInterval = time.Minute

type TaintReconciler struct {
	Client         client.Client
	ClassNamespace string
	Remotes        *Remotes
}

func (r *TaintReconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("control-plane-taint").
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the control-plane taint reconciler: %w", err)
	}
	return nil
}

func (r *TaintReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := r.reconcileOnce(ctx, req)
	return quietWait(ctx, result, err)
}

func (r *TaintReconciler) reconcileOnce(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := r.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !Owns(cluster, r.ClassNamespace) || !cluster.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !found {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	if err := taintControlPlanes(ctx, workload.client, wantsWorkers(cluster), autoscaled(cluster)); err != nil {
		r.Remotes.forget(cluster)
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: workerCheckInterval}, nil
}

func wantsWorkers(cluster *clusterv1.Cluster) bool {
	return slices.ContainsFunc(cluster.Spec.Topology.Workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool {
		return workerRange(&md).most > 0
	})
}

func taintControlPlanes(ctx context.Context, workload client.Client, wantsWorkers, autoscaled bool) error {
	nodes := &corev1.NodeList{}
	if err := workload.List(ctx, nodes); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	isControlPlane := func(n corev1.Node) bool { _, ok := n.Labels[controlPlaneRole]; return ok }
	isTaint := func(t corev1.Taint) bool { return controlPlaneTaint.MatchTaint(&t) }
	tainted := autoscaled || wantsWorkers && slices.ContainsFunc(nodes.Items, func(n corev1.Node) bool { return !isControlPlane(n) })
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if !isControlPlane(*n) || slices.ContainsFunc(n.Spec.Taints, isTaint) == tainted {
			continue
		}
		before := n.DeepCopy()
		if tainted {
			n.Spec.Taints = append(n.Spec.Taints, controlPlaneTaint)
		} else {
			n.Spec.Taints = slices.DeleteFunc(n.Spec.Taints, isTaint)
		}
		if err := workload.Patch(ctx, n, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("changing the taints of node %s: %w", n.Name, err)
		}
	}
	return nil
}
