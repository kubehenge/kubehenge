// docsBase is where the documentation of a cluster's settings is published.
const docsBase = "https://kubehenge.dev/docs/clusters#";

/** signInDocs is the section of docs/install.md on how long a sign-in lasts. */
export const signInDocs = "https://kubehenge.dev/docs/install#sign-in";

/** settingsDocs is the section of docs/clusters.md that explains each Options dialog, by its title. */
export const settingsDocs: Record<string, string> = {
  "Edit autoscaler": "autoscaling",
  "Edit backups": "backup-settings",
  "Set up backups": "backup-settings",
  "Edit certificates": "certificate-settings",
  "Edit Cluster Mesh": "cluster-mesh-load-balancer-and-proxy",
  "Edit load balancer": "cluster-mesh-load-balancer-and-proxy",
  "Edit egress proxy": "cluster-mesh-load-balancer-and-proxy",
  "Edit node OS": "change-settings",
  "Edit identity providers": "pod-security-and-identity-providers",
  "Edit pod security": "pod-security-and-identity-providers",
  "Edit CIS hardening": "cis-hardening",
  "Edit Headlamp": "headlamp-logs-and-istio",
  "Edit logs": "headlamp-logs-and-istio",
  "Edit monitoring": "monitoring-settings",
  "Edit Rancher": "rancher-settings",
  "Edit GitOps": "gitops-settings",
  "Edit automatic upgrades": "automatic-upgrades-and-add-on-charts",
  "Edit database limit": "etcd-size",
  "Edit etcd snapshots": "etcd-snapshots",
  "Edit firewall": "firewall",
  "Edit wait for node": "change-settings",
  "Edit namespace labels": "change-settings",
  "Edit node customisation": "node-customisation",
  "Edit release mirror": "a-clusters-own-release-mirror",
  "Edit registry mirrors": "proxy-and-mirrors",
  "Edit trusted CAs": "authorities",
  "Edit placement": "placement",
};

/** docsLink is the address of the documentation of the dialog with this title, if it has any. */
export function docsLink(title: string): string | undefined {
  const section = settingsDocs[title];
  return section === undefined ? undefined : docsBase + section;
}
