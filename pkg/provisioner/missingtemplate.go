package provisioner

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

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

func NodeOSTitle(o templates.NodeOS) string {
	if f, r, err := templates.ReleaseOf(o); err == nil {
		if o.FIPS {
			return f.Title() + " " + r.Name + " FIPS"
		}
		return f.Title() + " " + r.Name
	}
	return o.String()
}

func validateTemplates(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil && old.Spec.Topology.Version == c.Spec.Topology.Version && !variableChanged(old, c, NodeOSVariable) && !variableChanged(old, c, TalosVersionVariable) {
		return nil
	}
	version := c.Spec.Topology.Version
	if isTalos(c) {
		var err error
		if version, err = TalosVersion(c); err != nil {
			return nil
		}
	}
	nodeOS, err := buildableNodeOS(c)
	if err != nil {
		return nil
	}
	if missing := MissingTemplate(class, string(distributionOf(c)), version, nodeOS); missing != "" {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology"), missing)}
	}
	return nil
}
