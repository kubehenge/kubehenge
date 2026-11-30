/** The pages of Administration, each the things that act on one object: the appliance, the management cluster, or what every cluster shares. */
export const adminViews = [
  {
    path: "",
    label: "Appliance",
    words: "appliance version upgrade interface address certificate renew rotate tls ca export backup proxmox",
  },
  {
    path: "management",
    label: "Management cluster",
    words:
      "management health settings edit apply credentials renew rotate kubeconfig talosconfig passphrase repair remove",
  },
  { path: "backups", label: "Backups", words: "backups etcd snapshots restore management" },
  { path: "templates", label: "Templates", words: "templates vm build refresh" },
  {
    path: "certificates",
    label: "Certificates",
    words: "cluster certificates dns-01 acme token shared credential",
  },
  { path: "notifications", label: "Notifications", words: "notifications monitoring alerts webhook ntfy email smtp" },
  { path: "activity", label: "Activity", words: "activity audit sign-ins who events" },
] as const;

export type AdminView = (typeof adminViews)[number]["path"];

/** The anchor of the key stored for every cluster's etcd snapshots, on the management cluster page. */
export const sharedKeyAnchor = "shared-backup-key";

export const adminPath = (view: AdminView): string => (view === "" ? "/administration" : `/administration/${view}`);
