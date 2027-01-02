package ui

import (
	"encoding/json"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

// demoSite is the demo's further Proxmox VE.
type demoSite struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	URL              string   `json:"url"`
	Nodes            []string `json:"nodes"`
	Storage          string   `json:"storage"`
	KubeadmTemplates []string `json:"kubeadmTemplates"`
}

func (f *demoFleet) siteObjects() ([]client.Object, error) {
	site := f.data.Site
	kubeadm, err := json.Marshal(map[string][]string{templates.DefaultNodeOS.String(): site.KubeadmTemplates})
	if err != nil {
		return nil, fmt.Errorf("the demo's kubeadm templates: %w", err)
	}
	own := func(distribution templates.Distribution, key, value string) map[string]any {
		return map[string]any{"distribution": string(distribution), annotationsKey: map[string]any{key: value}}
	}
	ready := func(kind string) map[string]any {
		return map[string]any{"type": kind, "status": "True", "reason": kind}
	}
	l := provisioner.NewLocationObject()
	l.SetNamespace(demoClassNamespace)
	l.SetName(site.ID)
	l.Object["spec"] = map[string]any{
		"displayName": site.Name, "url": site.URL, "storages": []any{site.Storage}, "bridges": []any{"vmbr0"},
	}
	l.Object["status"] = map[string]any{
		conditionsKey: []any{ready(provisioner.LocationReady), ready(provisioner.LocationReachable)},
		"templates": []any{
			own(templates.Kubeadm, provisioner.KubeadmVersionsAnnotation, string(kubeadm)),
			own(templates.Talos, provisioner.TalosTemplatesAnnotation, templates.DefaultTalosVersion),
			own(templates.K3s, provisioner.NodeOSTemplatesAnnotation, templates.DefaultNodeOS.String()),
			own(templates.RKE2, provisioner.NodeOSTemplatesAnnotation, templates.DefaultNodeOS.String()),
		},
	}
	return []client.Object{l, &corev1.Secret{
		Namespace: demoClassNamespace, Name: provisioner.SecretOfLocation(site.ID, ""),
		Data: map[string][]byte{provisioner.LocationTokenKey: []byte(demoName)},
	}}, nil
}

func (f *demoFleet) nodesOf(location string) []string {
	if location == "" {
		return f.data.ProxmoxNodes
	}
	return f.data.Site.Nodes
}

// on leaves out the VMs of the demo's other Proxmox VE.
func (a *demoAccounts) on(members []pve.Member) []pve.Member {
	return slices.DeleteFunc(slices.Clone(members), func(m pve.Member) bool {
		return !slices.Contains(a.fleet.nodesOf(a.location), m.Node)
	})
}
