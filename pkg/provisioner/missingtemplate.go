package provisioner

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// MissingTemplate says why no cluster of the class on the node OS, or none of that version ("" for
// any), can be built yet: its machines are cloned from a template the controller did not find in
// the template pool, and would wait for ever. Until the controller has looked, it says nothing. The
// version of a Talos cluster is its Talos release, and its node OS is empty.
func MissingTemplate(class *clusterv1.ClusterClass, distribution, version string, nodeOS templates.NodeOS) string {
	const buildsIt = ". An administrator builds it in Administration"
	title := NodeOSTitle(nodeOS)
	switch distribution {
	case string(templates.Kubeadm):
		raw, ok := class.Annotations[KubeadmVersionsAnnotation]
		if !ok {
			return ""
		}
		recorded, err := ParseKubeadmVersions(raw)
		if err != nil {
			return ""
		}
		versions := recorded[nodeOS.String()]
		switch {
		case len(versions) == 0:
			return "no kubeadm VM template on " + title + " yet" + buildsIt
		case version != "" && !slices.Contains(versions, version):
			return "no kubeadm " + version + " VM template on " + title + " yet" + buildsIt
		}
	case string(templates.RKE2), string(templates.K3s):
		recorded, ok := class.Annotations[NodeOSTemplatesAnnotation]
		if ok && !slices.Contains(strings.Split(recorded, ","), nodeOS.String()) {
			return "no " + templates.Distribution(distribution).Title() + " VM template on " + title + " yet" + buildsIt
		}
	case string(templates.Talos):
		recorded, ok := class.Annotations[TalosTemplatesAnnotation]
		switch {
		case !ok:
		case recorded == "":
			return "no Talos VM template yet" + buildsIt
		case version != "" && !slices.Contains(strings.Split(recorded, ","), version):
			return "no Talos " + version + " VM template yet" + buildsIt
		}
	}
	return ""
}

// NodeOSTitle is a node OS as people read it, such as AlmaLinux 10 or AlmaLinux 10 FIPS.
func NodeOSTitle(o templates.NodeOS) string {
	if f, r, err := templates.ReleaseOf(o); err == nil {
		if o.FIPS {
			return f.Title() + " " + r.Name + " FIPS"
		}
		return f.Title() + " " + r.Name
	}
	return o.String()
}

// validateTemplates refuses a cluster whose node OS or version has no VM template, when it is
// created or its node OS or version changes.
func validateTemplates(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil && old.Spec.Topology.Version == c.Spec.Topology.Version && !variableChanged(old, c, NodeOSVariable) && !variableChanged(old, c, TalosVersionVariable) {
		return nil
	}
	version := c.Spec.Topology.Version
	if isTalos(c) {
		var err error
		if version, err = TalosVersion(c); err != nil {
			// The class's schema refuses a cluster without it.
			return nil
		}
	}
	nodeOS, err := buildableNodeOS(c)
	if err != nil {
		// A node OS that cannot be built is refused by its own check.
		return nil
	}
	if missing := MissingTemplate(class, string(distributionOf(c)), version, nodeOS); missing != "" {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology"), missing)}
	}
	return nil
}
