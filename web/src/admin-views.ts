/** The pages of Administration, each the things that act on one object: the appliance, the management cluster, or what every cluster shares. */
export const adminViews = [
  {
    path: "",
    label: "Appliance",
    words: "appliance version upgrade export proxmox",
  },
  {
    path: "management",
    label: "Management cluster",
    words:
      "management health settings edit apply credentials renew rotate kubeconfig talosconfig passphrase repair remove",
  },
  { path: "backups", label: "Backups", words: "backups etcd snapshots restore management key s3 target" },
  { path: "templates", label: "Templates", words: "templates vm build refresh schedule" },
  {
    path: "certificates",
    label: "Certificates",
    words: "certificates interface address tls ca renew rotate cluster dns-01 acme token shared credential",
  },
  { path: "notifications", label: "Notifications", words: "notifications monitoring alerts webhook ntfy email smtp" },
  { path: "activity", label: "Activity", words: "activity audit sign-ins who events" },
  { path: "tokens", label: "API tokens", words: "api tokens create revoke secret login command line" },
] as const;

export type AdminView = (typeof adminViews)[number]["path"];

/** The anchor of the key stored for every cluster's etcd snapshots, on the Backups page. */
export const sharedKeyAnchor = "shared-backup-key";

export const adminPath = (view: AdminView): string => (view === "" ? "/administration" : `/administration/${view}`);

/** The management cluster's settings form has an address of its own, so Back, reload and a link all hold. */
export const managementEditPath = `${adminPath("management")}/edit`;
