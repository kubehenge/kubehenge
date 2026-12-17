package provisioner

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// defaultStorageClass is the name of the StorageClass the CSI plugin's chart creates in every
// cluster.
const defaultStorageClass = "proxmox"

// driveParameters are the drive options of the default StorageClass. discard lets the storage take
// back the blocks a pod frees: without it a thin pool only ever grows. backup stays at the plugin's
// own default of off.
func driveParameters() map[string]any {
	return map[string]any{"discard": "on", "ssd": "true"}
}

// defaultStorageClassParameters are the parameters of the default StorageClass that Kubehenge sets.
func defaultStorageClassParameters(storage string) map[string]string {
	return map[string]string{"storage": storage, "discard": "on", "ssd": "true"}
}

// StorageClassesVariable is the cluster variable that lists StorageClasses beside the default one.
const StorageClassesVariable = "storageClasses"

// StorageClassSpec is one extra StorageClass of a cluster: its name and the Proxmox VE storage it
// puts volumes on. Its other parameters are the default class's.
type StorageClassSpec struct {
	Name    string `json:"name"`
	Storage string `json:"storage"`
}

// storageClassesOf reads the cluster's extra StorageClasses.
func storageClassesOf(cluster *clusterv1.Cluster) ([]StorageClassSpec, error) {
	classes, _, err := optionalVariable[[]StorageClassSpec](cluster, StorageClassesVariable)
	return classes, err
}

// storageClassValue is one entry of the CSI plugin chart's storageClass list.
func storageClassValue(name, storage string) map[string]any {
	return map[string]any{
		"name":          name,
		"storage":       storage,
		"reclaimPolicy": string(corev1.PersistentVolumeReclaimDelete),
		"fstype":        "ext4",
		// The chart renders only ssd and cache of the drive's options, so discard travels as an
		// extra parameter beside ssd.
		"extraParameters": driveParameters(),
	}
}

// storageClassValues is the CSI plugin chart's storageClass list: the default class, then the extra ones.
func storageClassValues(storage string, extra []StorageClassSpec) []any {
	def := storageClassValue(defaultStorageClass, storage)
	def[annotationsKey] = map[string]any{"storageclass.kubernetes.io/is-default-class": strconv.FormatBool(true)}
	classes := make([]any, 0, len(extra)+1)
	classes = append(classes, def)
	for _, c := range extra {
		classes = append(classes, storageClassValue(c.Name, c.Storage))
	}
	return classes
}

// storagesOf are the storages of the extra StorageClasses.
func storagesOf(classes []StorageClassSpec) []string {
	out := make([]string, len(classes))
	for i, c := range classes {
		out[i] = c.Storage
	}
	return out
}

// clusterStorages are the storages a cluster's volumes are made on: its storage variable and those
// of its extra StorageClasses.
func clusterStorages(c *clusterv1.Cluster) ([]string, error) {
	storage, _, err := optionalVariable[string](c, "storage")
	if err != nil {
		return nil, err
	}
	extra, err := storageClassesOf(c)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range append([]string{storage}, storagesOf(extra)...) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

// checkStorageClasses refuses extra StorageClasses whose name is not a Kubernetes name, repeats
// another's or the default's, or that name no storage.
func checkStorageClasses(c *clusterv1.Cluster) error {
	classes, err := storageClassesOf(c)
	if err != nil {
		return err
	}
	seen := map[string]bool{defaultStorageClass: true}
	for _, class := range classes {
		if problems := validation.IsDNS1123Subdomain(class.Name); len(problems) > 0 {
			return fmt.Errorf("StorageClass name %q is not a valid Kubernetes name: %s", class.Name, problems[0])
		}
		if seen[class.Name] {
			return fmt.Errorf("StorageClass name %s is taken. Give each class a name of its own", class.Name)
		}
		seen[class.Name] = true
		if class.Storage == "" {
			return fmt.Errorf("StorageClass %s needs a storage. Choose one of the cluster's storages", class.Name)
		}
	}
	return nil
}

// retireStaleStorageClass deletes each of the cluster's StorageClasses, the default and the extra
// ones, whose parameters are not the ones Kubehenge sets, because Kubernetes refuses a change to
// them and the CSI plugin's release would never upgrade. The release creates it again with the
// right ones. Volumes keep working, as they name the class only as a string. It reports whether it
// deleted a class.
func (r *Reconciler) retireStaleStorageClass(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	storage, set, err := optionalVariable[string](cluster, "storage")
	if err != nil || !set {
		return false, err
	}
	extra, err := storageClassesOf(cluster)
	if err != nil {
		return false, err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		// Without a kubeconfig the cluster has no StorageClass to retire.
		return false, err
	}
	deleted := false
	for _, want := range append([]StorageClassSpec{{Name: defaultStorageClass, Storage: storage}}, extra...) {
		gone, err := r.retireStorageClass(ctx, cluster, workload, want)
		if err != nil {
			return deleted, err
		}
		deleted = deleted || gone
	}
	return deleted, nil
}

// retireStorageClass deletes one StorageClass whose parameters are stale, and reports whether it did.
func (r *Reconciler) retireStorageClass(ctx context.Context, cluster *clusterv1.Cluster, workload remote, want StorageClassSpec) (bool, error) {
	class := &storagev1.StorageClass{}
	if err := workload.client.Get(ctx, client.ObjectKey{Name: want.Name}, class); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		// The next resync looks again: a cluster whose API does not answer has more to wait on than this.
		ctrl.LoggerFrom(ctx).Info("cannot read the cluster's StorageClass", "class", want.Name, "error", err.Error())
		return false, nil
	}
	if !storageClassStale(class, want.Storage) {
		return false, nil
	}
	if err := workload.client.Delete(ctx, class, client.Preconditions{UID: &class.UID}); err != nil && !apierrors.IsNotFound(err) {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("deleting the StorageClass %s to create it again: %w", want.Name, err)
	}
	ctrl.LoggerFrom(ctx).Info("deleted the StorageClass so that the CSI plugin creates it with the current parameters", "class", want.Name)
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeNormal, "StorageClassRecreated", "RecreateStorageClass",
			"the StorageClass %s has other parameters than its storage asks for and is created again", want.Name)
	}
	return true, nil
}

// storageClassStale reports whether any parameter Kubehenge sets differs on the class.
func storageClassStale(class *storagev1.StorageClass, storage string) bool {
	for k, want := range defaultStorageClassParameters(storage) {
		if class.Parameters[k] != want {
			return true
		}
	}
	return false
}
