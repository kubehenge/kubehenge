package provisioner

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const CloudFailedReason = "ProxmoxObjectsFailed"

const cloudErrorPrefix = "creating the cluster's Proxmox VE objects: "

type cloudError struct{ err error }

func (e *cloudError) Error() string { return cloudErrorPrefix + e.err.Error() }
func (e *cloudError) Unwrap() error { return e.err }

func failureReason(err error) string {
	if _, ok := errors.AsType[*cloudError](err); ok {
		return CloudFailedReason
	}
	return ReconcileFailedReason
}

func cloudFailure(c *clusterv1.Cluster) string {
	cond := meta.FindStatusCondition(c.Status.Conditions, KubehengeReadyCondition)
	if cond == nil || cond.Reason != CloudFailedReason {
		return ""
	}
	return strings.TrimPrefix(cond.Message, cloudErrorPrefix)
}

// checkStorageListed refuses a storage outside the module's workload_datastores: the clusters' tokens
// hold rights on those alone, so a VM or volume on another fails with a permission error.
func checkStorageListed(c *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	chosen, err := clusterStorages(c)
	if err != nil {
		return err
	}
	allowed := StorageChoices(class)
	if allowed == nil {
		return nil
	}
	for _, s := range chosen {
		if !slices.Contains(allowed, s) {
			return errors.New(StorageNotListed(s, allowed))
		}
	}
	return nil
}

func StorageNotListed(storage string, allowed []string) string {
	return fmt.Sprintf("storage %s is not in workload_datastores (%s), so the clusters' tokens have no rights there. "+
		"Add it to workload_datastores of the management cluster's module and apply it", storage, strings.Join(allowed, ", "))
}

func StorageChoices(class *clusterv1.ClusterClass) []string {
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		if v.Name != "storage" || len(v.Schema.OpenAPIV3Schema.Enum) == 0 {
			continue
		}
		var out []string
		for _, e := range v.Schema.OpenAPIV3Schema.Enum {
			var s string
			if json.Unmarshal(e.Raw, &s) == nil {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
