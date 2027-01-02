export const adminGroups = ["Platform", "People", "Operation", "More"] as const;

export const adminViews = [
  {
    path: "updates",
    group: "Platform",
    label: "Updates",
    words: "updates appliance version upgrade automatic token time zone",
  },
  {
    path: "management",
    group: "Platform",
    label: "Management cluster",
    words:
      "management health settings apply credentials renew rotate kubeconfig talosconfig passphrase repair remove nodes image bridge vlan mtu address gateway subnets",
  },
  {
    path: "proxmox",
    group: "Platform",
    label: "Proxmox VE",
    words: "proxmox storage datastore bridge vm id range ha boot logs connection certificate check",
  },
  {
    path: "network",
    group: "Platform",
    label: "Network",
    words: "network dns search domains time servers time zone proxy registry chart release mirror",
  },
  {
    path: "certificates",
    group: "Platform",
    label: "Certificates",
    words: "certificates interface address tls ca site ca renew rotate cluster dns-01 acme token shared credential",
  },
  {
    path: "access",
    group: "People",
    label: "Access",
    words: "access oidc sso identity providers headlamp namespace sign-in session rights permissions roles",
  },
  { path: "tokens", group: "People", label: "API tokens", words: "api tokens create revoke secret login command line" },
  { path: "activity", group: "People", label: "Activity", words: "activity audit sign-ins who events kubectl changes" },
  {
    path: "backups",
    group: "Operation",
    label: "Backups",
    words: "backups etcd snapshots restore export management key s3 target",
  },
  { path: "templates", group: "Operation", label: "Templates", words: "templates vm build refresh schedule" },
  {
    path: "notifications",
    group: "Operation",
    label: "Notifications",
    words: "notifications monitoring alerts webhook ntfy email smtp",
  },
  {
    path: "plugins",
    group: "More",
    label: "Plugins",
    words: "plugins headlamp update version hold roll back retry",
  },
] as const;

export type AdminView = (typeof adminViews)[number]["path"];

export const adminName = (view: AdminView | "", editing: boolean): string => {
  if (editing) {
    return "Edit settings";
  }
  return adminViews.find((v) => v.path === view)?.label ?? "Administration";
};

export const targetKeyAnchor = "backup-targets";

export const adminPath = (view: AdminView): string => `/administration/${view}`;

export const managementEditPath = `${adminPath("management")}/edit`;
