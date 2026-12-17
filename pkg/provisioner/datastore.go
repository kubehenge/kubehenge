package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const csiVariable = "csi"

type CSI struct {
	DatastoreAllocate bool `json:"datastoreAllocate,omitempty"`
	VolumeSnapshots   bool `json:"volumeSnapshots,omitempty"`
}

func csiOf(cluster *clusterv1.Cluster) (CSI, error) {
	c, _, err := optionalVariable[CSI](cluster, csiVariable)
	return c, err
}

func variableChanged(old, c *clusterv1.Cluster, name string) bool {
	was, _, err1 := optionalVariable[json.RawMessage](old, name)
	is, _, err2 := optionalVariable[json.RawMessage](c, name)
	return err1 != nil || err2 != nil || !bytes.Equal(was, is)
}

// TemplateStoragesAnnotation lists the storages the templates have disks on: Datastore.Allocate on
// one would let a cluster delete the templates every machine is cloned from.
const TemplateStoragesAnnotation = "kubehenge.dev/template-storages"

type DatastoreAllocate struct {
	Role       string
	Management []string
}

func (d DatastoreAllocate) Refusal(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, clusters []clusterv1.Cluster, classNamespace string) (string, error) {
	storage, _, err := optionalVariable[string](cluster, "storage")
	if err != nil || storage == "" {
		return "", err
	}
	csi, err := csiOf(cluster)
	if err != nil {
		return "", err
	}
	if csi.DatastoreAllocate {
		switch {
		case d.Role == "":
			return "clusters may not hold Datastore.Allocate. Ask an administrator to allow it", nil
		case slices.Contains(d.Management, storage):
			return fmt.Sprintf("Datastore.Allocate is not allowed on storage %s, which the management cluster uses", storage), nil
		case class != nil && slices.Contains(splitList(class.Annotations[TemplateStoragesAnnotation]), storage):
			return fmt.Sprintf("Datastore.Allocate is not allowed on storage %s, which holds VM templates", storage), nil
		}
	}
	for i := range clusters {
		other := &clusters[i]
		if other.Namespace == cluster.Namespace && other.Name == cluster.Name || !Owns(other, classNamespace) {
			continue
		}
		if s, _, err := optionalVariable[string](other, "storage"); err != nil || s != storage {
			continue
		}
		if csi.DatastoreAllocate {
			return fmt.Sprintf("Datastore.Allocate is not allowed on storage %s, which cluster %s/%s uses too", storage, other.Namespace, other.Name), nil
		}
		if theirs, err := csiOf(other); err == nil && theirs.DatastoreAllocate {
			return fmt.Sprintf("cluster %s/%s holds Datastore.Allocate on storage %s. Choose another storage", other.Namespace, other.Name, storage), nil
		}
	}
	return "", nil
}

func (h *Hooks) checkDatastoreAllocate(ctx context.Context, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	clusters := &clusterv1.ClusterList{}
	if err := h.Reader.List(ctx, clusters); err != nil {
		return fmt.Errorf("listing clusters: %w", err)
	}
	refused, err := h.DatastoreAllocate.Refusal(cluster, class, clusters.Items, h.ClassNamespace)
	if err != nil {
		return err
	}
	if refused != "" {
		return errors.New(refused)
	}
	return nil
}
