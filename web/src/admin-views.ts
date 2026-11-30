/** The pages of Administration, each a few things an administrator looks after together. */
export const adminViews = [
  { path: "", label: "Appliance", words: "appliance version upgrades repair credentials passphrase" },
  { path: "management", label: "Management cluster", words: "management settings apply remove health" },
  { path: "backups", label: "Backups", words: "backups etcd snapshots restore management" },
  { path: "templates", label: "Templates", words: "templates vm build refresh" },
  {
    path: "certificates",
    label: "Certificates",
    words: "certificates interface tls https upload replace self-signed fingerprint expires dns-01 token renew rotate",
  },
  { path: "notifications", label: "Notifications", words: "notifications monitoring alerts webhook ntfy email smtp" },
  { path: "activity", label: "Activity", words: "activity audit sign-ins who events" },
] as const;

export type AdminView = (typeof adminViews)[number]["path"];

/** The anchor of the key stored for every cluster's etcd snapshots, on the management cluster page. */
export const sharedKeyAnchor = "shared-backup-key";

export const adminPath = (view: AdminView): string => (view === "" ? "/administration" : `/administration/${view}`);
