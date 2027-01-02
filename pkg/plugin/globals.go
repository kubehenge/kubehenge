package plugin

// DefaultStorageClass is the storage class of every cluster.
const DefaultStorageClass = "proxmox"

// Globals is what every plugin chart is told about its cluster, as global.kubehenge.
type Globals struct {
	ClusterName, Distribution, Domain, StorageClass string
	Proxy                                           map[string]any
}

func (g Globals) Values() map[string]any {
	proxy := g.Proxy
	if proxy == nil {
		proxy = map[string]any{}
	}
	return map[string]any{"kubehenge": map[string]any{
		"clusterName":  g.ClusterName,
		"distribution": g.Distribution,
		"domain":       g.Domain,
		"storageClass": g.StorageClass,
		"proxy":        proxy,
	}}
}
