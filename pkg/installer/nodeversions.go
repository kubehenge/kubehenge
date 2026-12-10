package installer

import (
	"context"
	"fmt"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// CheckNodeVersions refuses a cluster with an online node below the supported Proxmox VE major
// version, naming the node. An offline node, and one whose version cannot be read, are not judged.
func (n *Node) CheckNodeVersions(ctx context.Context) error {
	out, err := n.run(ctx, "pvesh", "get", "/nodes", "--output-format", "json")
	if err != nil {
		return nil //nolint:nilerr // a node on its own, or one that cannot list the cluster, has only its own version to judge, which NewEnv has checked.
	}
	for _, m := range jsonList(out) {
		name := str(m, "node")
		if name == "" || str(m, "status") != "online" {
			continue
		}
		raw, err := n.run(ctx, "pvesh", "get", "/nodes/"+name+"/version", "--output-format", "json")
		if err != nil {
			continue
		}
		var version map[string]any
		if list := jsonList("[" + raw + "]"); len(list) == 1 {
			version = list[0]
		}
		have := str(version, "version")
		if major := pve.MajorOf(have); major > 0 && major < pve.MinMajor {
			return userErr(fmt.Sprintf("node %s runs Proxmox VE %s", name, have), fmt.Sprintf("Upgrade that node to Proxmox VE %d first, then run the installer again", pve.MinMajor))
		}
	}
	return nil
}
