import { Fragment, useEffect, useId, useState, type ComponentType, type JSX } from "react";

import {
  AlertingFields,
  alertingOf,
  alertingProblem,
  alertingText,
  alertingVariable,
  type AlertingForm,
} from "./Alerting";
import { api } from "./api";
import { backupsOf, backupsText } from "./Backups";
import { GateButton, Submit } from "./blocked";
import { CertificatesDialog, certificatesOf, certificatesText } from "./Certificates";
import { ClusterMeshDialog, meshOf, meshText, runsCilium } from "./ClusterMesh";
import { UpgradesDialog, describe, inZone, refreshesNodes, upgradePolicy } from "./ClusterUpgrades";
import { CredentialField } from "./CredentialField";
import { csiOn, csiWith, snapshotsOn, useCSIOffer, useSnapshotsOffer } from "./CsiPlugin";
import { EgressDialog, egressOf, egressText, hasManagementProxy } from "./EgressProxy";
import { EtcdDialog, etcdQuotaOf, etcdText } from "./EtcdSize";
import { clusterFirewallText, firewallOf, FirewallDialog, securityGroupsOf } from "./Firewall";
import { GitOpsDialog, gitOpsOf, gitOpsText } from "./GitOps";
import { HostOutageDialog, graceOf, graceText, graceVariable } from "./HostOutage";
import { LoadBalancerDialog, loadBalancerOf, loadBalancerText } from "./LoadBalancer";
import { LogsDialog, logsNeedMonitoring, logsOf, logsText } from "./Logs";
import { labelsOf, labelsText } from "./namespace-labels";
import { NamespaceLabelsDialog } from "./NamespaceLabels";
import { choiceOf, familyLabels, hostnameProblem, maxDNSNameLength } from "./network";
import { nodeCustomisationOf, nodeCustomisationText } from "./node-customisation";
import { choosable, cpuNote, findNodeOS, fipsCNI, nodeOSKey, nodeOSRef } from "./node-os";
import { NodeCustomisationDialog } from "./NodeCustomisation";
import {
  MirrorsDialog,
  ReleaseMirrorDialog,
  TrustedCAsDialog,
  mirrorsOf,
  mirrorsText,
  releaseMirrorOf,
  releaseMirrorText,
  trustedOf,
  trustedText,
  useReleaseMirrorDefault,
} from "./NodeSite";
import { OIDCProviders, cleanProviders, oidcProblems, oidcProviders } from "./OIDCProviders";
import {
  PlacementDialog,
  haGroupsOn,
  haOn,
  haText,
  placeOf,
  placeText,
  useHAGroupsOffered,
  useHAOffered,
} from "./Placement";
import { PodSecurityFields, cisInfo, cisText, enforced, podSecurityOf, podSecurityText } from "./PodSecurity";
import { useStaging } from "./staging-context";
import { TalosDialog, offeredReleases, talosOf, talosTargets, useTalosReleases } from "./Talos";
import type { ChangeRequest, Cluster, NodeOSChoice, OIDCProvider, PodSecurityCheck } from "./types";
import {
  Dialog,
  ErrorBox,
  Field,
  Info,
  ReadError,
  Skeleton,
  type Once,
  clusterCNI,
  errorMessage,
  filled,
  sentence,
  headlampHint,
  headlampText,
  headlampViewHint,
  headlampViewLabel,
  istioHint,
  istioText,
  registeredWithRancher,
  csiText,
  haGroupsText,
  snapshotsText,
  stageLabel,
  useChange,
  ReadDialog,
  siteZone,
  useClasses,
  InlineForm,
  useInline,
} from "./ui";
import { flag, record, text, texts } from "./values";
import { VMIDRangeDialog, vmIDRangeOf, vmIDRangeText, vmIDVariable } from "./VmidRange";

/** What the Options view changes, each through a dialog of its own. */
export type OptionAction =
  | "nodeOS"
  | "placement"
  | "hostOutage"
  | "vmIDRange"
  | "headlamp"
  | "monitoring"
  | "logs"
  | "podSecurity"
  | "cis"
  | "clusterMesh"
  | "loadBalancer"
  | "rancher"
  | "gitops"
  | "egressProxy"
  | "registryMirrors"
  | "trustedCAs"
  | "releaseMirror"
  | "firewall"
  | "upgrades"
  | "certificates"
  | "namespaceLabels"
  | "talos"
  | "etcd"
  | "nodeCustomisation"
  | "oidc";

/** A setting the Options view lists, and the action of the dialog that changes it. */
export interface OptionRow<A extends string = OptionAction> {
  label: string;
  /** What the setting is, in a few words under its label. */
  help?: string;
  value: string;
  /** The part of the Options view the setting is listed in. */
  group: OptionGroup;
  action?: A;
  button?: string;
  /** How the row's button names what it changes, for those who hear it out of the grid. */
  name?: string;
  /** What the setting does or why it has no Edit, in a few words under its value. */
  note?: string;
  /** Why the row's button is off, shown beside it, such as no newer release to move to. */
  off?: string;
  /** A setting that is on or off, turned on or off from its row. With an action too, the action edits its other fields once it is on. */
  toggle?: Toggle;
  /** The read the row waits on: shown, loading or failed with a retry, in place of its value. */
  read?: Once<unknown>;
  /**
   * A setting that is on or off and needs input when on: its switch opens the dialog's form under
   * the row. lock is why the switch cannot be flipped from where it stands. edit is false where
   * nothing is left to edit once it is on.
   */
  form?: { on: boolean; lock?: string | undefined; edit?: boolean; off?: ChangeRequest; offNote?: string };
}

/** The parts of the Options view, in their order. */
export const optionGroups = ["Nodes", "Network", "Add-ons", "Security", "Maintenance"] as const;
export type OptionGroup = (typeof optionGroups)[number];

/** Toggle is a setting turned on or off from its row: it stages the change, as a dialog's Save does. */
export interface Toggle {
  on: (c: Cluster) => boolean;
  /** The change that switches it, from the cluster as staged so far. */
  request: (c: Cluster, on: boolean) => ChangeRequest;
  /** What keeps it from being switched on, when it is off. */
  problem?: string | undefined;
  /** What keeps it from being switched off, when it is on. */
  holds?: (c: Cluster) => string | undefined;
  /** What switching it on brings, shown while that is staged. */
  consequence?: string;
  /** Set where a staged off differs from the cluster's own setting even when it reads as false. */
  exact?: boolean;
}

export function OptionDialog({
  action,
  cluster: c,
  onClose,
}: {
  action: OptionAction;
  cluster: Cluster;
  onClose: () => void;
}): JSX.Element {
  if (action === "headlamp" || action === "monitoring") {
    return <HostedAddonDialog cluster={c} addon={action} onClose={onClose} />;
  }
  const dialogs: Record<
    Exclude<OptionAction, "headlamp" | "monitoring">,
    (props: { cluster: Cluster; onClose: () => void }) => JSX.Element | null
  > = {
    logs: LogsDialog,
    podSecurity: PodSecurityDialog,
    cis: CISDialog,
    clusterMesh: ClusterMeshDialog,
    loadBalancer: LoadBalancerDialog,
    rancher: RancherDialog,
    gitops: GitOpsDialog,
    egressProxy: EgressDialog,
    registryMirrors: MirrorsDialog,
    trustedCAs: TrustedCAsDialog,
    releaseMirror: ReleaseMirrorDialog,
    firewall: FirewallDialog,
    upgrades: UpgradesDialog,
    certificates: CertificatesDialog,
    namespaceLabels: NamespaceLabelsDialog,
    nodeOS: NodeOSDialog,
    placement: PlacementDialog,
    hostOutage: HostOutageDialog,
    vmIDRange: VMIDRangeDialog,
    talos: TalosDialog,
    etcd: EtcdDialog,
    nodeCustomisation: NodeCustomisationDialog,
    oidc: OIDCDialog,
  };
  const Chosen = dialogs[action];
  return <Chosen cluster={c} onClose={onClose} />;
}

interface HostedValue {
  enabled?: boolean | undefined;
  hostname?: string | undefined;
  tlsSecret?: string | undefined;
  /** Headlamp's access: token, or view for everyone through its own account. */
  access?: string | undefined;
}

function hostedValue(v: unknown): HostedValue {
  const r = record(v);
  return {
    enabled: flag(r["enabled"]),
    hostname: text(r["hostname"]),
    tlsSecret: text(r["tlsSecret"]),
    access: text(r["access"]),
  };
}

interface RancherValue {
  install?: boolean | undefined;
  hostname?: string | undefined;
  register?: boolean | undefined;
}

function rancherValue(v: unknown): RancherValue {
  const r = record(v);
  return { install: flag(r["install"]), hostname: text(r["hostname"]), register: flag(r["register"]) };
}

/** rancherToggle registers the cluster with the Rancher another Kubehenge cluster runs, or stops. */
const rancherToggle: Toggle = {
  // Register is on when left out, so a staged false is never the same as the cluster's own setting.
  exact: true,
  on: (c) => rancherValue(c.variables["rancher"]).register !== false,
  request: (c, on) => ({ variables: { rancher: { ...record(c.variables["rancher"]), register: on } } }),
};

function rancherText(r: RancherValue): string {
  if (r.install === true) {
    return filled(r.hostname) ? `Installed at ${r.hostname}` : "Installed";
  }
  return r.register === false ? "Not registered" : registeredWithRancher;
}

// nodeOSRows is the node OS's row, for every cluster but a Talos one, whose nodes run Talos.
const nodeOSRows = (c: Cluster, offered: Offered): OptionRow[] =>
  c.nodeOS
    ? [
        {
          label: "Node OS",
          help: "The operating system on every node",
          value: c.nodeOS.title,
          group: "Nodes",
          action: "nodeOS",
          name: "the node OS",
          ...(offered.nodeOSChoice === false && { off: "No other node OS" }),
        },
      ]
    : [];

/** Which of the settings that a class or the user's rights offer only at times a cluster offers. */
export interface Offered {
  ha: boolean;
  csi: boolean;
  snapshots: boolean;
  haGroups: boolean;
  /** What keeps the CSI plugin's newest release or volume snapshots from being switched on. */
  csiProblem?: string | undefined;
  snapshotsProblem?: string | undefined;
  /** Whether the cluster's class has a management proxy to offer, undefined while unknown. */
  managementProxy?: boolean | undefined;
  /** The management cluster's release mirror, empty for GitHub, undefined while unknown. */
  releaseMirror?: string | undefined;
  /** The zone an upgrade window naming none runs in, UTC while unknown. */
  zone?: string | undefined;
  /** Whether the cluster's class has another node OS to move to, undefined while unknown. */
  nodeOSChoice?: boolean | undefined;
  /** The reads a row waits on while they have not answered, so that it shows them instead of dropping. */
  haRead?: Once<unknown> | undefined;
  csiRead?: Once<unknown> | undefined;
  snapshotsRead?: Once<unknown> | undefined;
}

/** everything offers every setting, for a list that has to show whatever a change sets. */
export const everything: Offered = { ha: true, csi: true, snapshots: true, haGroups: true };

// takesReleaseMirror holds for the distributions whose classes offer a release mirror of their own.
const takesReleaseMirror = (c: Cluster): boolean => c.distribution === "rke2" || c.distribution === "k3s";

/** useOffered reads which of the settings offered only at times a cluster offers. */
export function useOffered(c: Cluster): Offered {
  const ha = useHAOffered(c.class, text(c.variables["storage"]));
  const csi = useCSIOffer(c);
  const snapshots = useSnapshotsOffer(c);
  const haGroups = useHAGroupsOffered(c);
  const releaseMirror = useReleaseMirrorDefault(c.class);
  const classes = useClasses().data;
  return {
    zone: classes === undefined ? undefined : siteZone(classes).inEffect,
    nodeOSChoice:
      classes === undefined ? undefined : movableOSes(classes.find((k) => k.name === c.class)?.nodeOSes ?? [], c),
    ha: ha.offered,
    haRead: ha.unread,
    csiRead: csi.unread,
    snapshotsRead: snapshots.unread,
    csi: csi.offered,
    snapshots: snapshots.offered,
    haGroups,
    csiProblem: csi.problem,
    snapshotsProblem: snapshots.problem,
    releaseMirror,
    managementProxy: classes === undefined ? undefined : hasManagementProxy(classes.find((k) => k.name === c.class)),
  };
}

const istioOn = (c: Cluster): boolean => flag(record(c.variables["istio"])["enabled"]) === true;

const haToggle: Toggle = {
  on: haOn,
  request: (_, on) => ({ variables: { proxmoxHA: on } }),
  consequence: "Nodes running HA VMs reboot if they lose quorum",
};

const haGroupsToggle: Toggle = {
  on: haGroupsOn,
  request: (_, on) => ({ variables: { ccm: { haGroups: on } } }),
  consequence: "The token gets Sys.Audit on /",
};

const firewallToggle: Toggle = {
  on: (c) => firewallOf(c.variables["firewall"]).on,
  request: (_, on) => ({ variables: { firewall: { enabled: on } } }),
  holds: (c) =>
    securityGroupsOf(c.variables["securityGroups"]) === "" ? undefined : "Security groups need the firewall on",
};

const istioToggle: Toggle = {
  on: istioOn,
  request: (_, on) => ({ variables: { istio: { enabled: on } } }),
  consequence: istioHint,
};

const csiToggle = (problem: string | undefined): Toggle => ({
  on: csiOn,
  request: (c, on) => ({ variables: { csi: csiWith(c, "datastoreAllocate", on) } }),
  problem,
  consequence: "The token gets Datastore.Allocate on the storage",
});

const snapshotsToggle = (problem: string | undefined): Toggle => ({
  on: snapshotsOn,
  request: (c, on) => ({ variables: { csi: csiWith(c, "volumeSnapshots", on) } }),
  problem,
  consequence: "Copies stay on their volume's node",
});

// offeredRows are the rows of the settings a class or the user's rights offer only at times.
function offeredRows(c: Cluster, offered: Offered): OptionRow[] {
  const rows: OptionRow[] = [];
  if (offered.ha || offered.haRead) {
    rows.push({
      label: "Proxmox VE HA",
      help: "Restarts VMs on another node when theirs fails",
      value: haText(haOn(c)),
      group: "Nodes",
      toggle: haToggle,
      ...(offered.haRead && { read: offered.haRead }),
    });
  }
  // A cluster that runs the newest release keeps the row after its administrator withdraws the
  // choice, so that it can be switched back.
  if (offered.csi || csiOn(c) || offered.csiRead) {
    rows.push({
      label: "CSI plugin",
      help: "Creates volumes on Proxmox VE storage",
      value: csiText(csiOn(c)),
      group: "Add-ons",
      toggle: csiToggle(offered.csiProblem),
      ...(offered.csiRead && { read: offered.csiRead }),
    });
  }
  if (offered.snapshots || snapshotsOn(c) || offered.snapshotsRead) {
    rows.push({
      label: "Volume snapshots",
      help: "Lets pods snapshot their volumes",
      value: snapshotsText(snapshotsOn(c)),
      group: "Add-ons",
      toggle: snapshotsToggle(offered.snapshotsProblem),
      ...(offered.snapshotsRead && { read: offered.snapshotsRead }),
    });
  }
  if (offered.haGroups || haGroupsOn(c)) {
    rows.push({
      label: "HA rule labels",
      help: "Labels nodes with their Proxmox VE HA groups",
      value: haGroupsText(haGroupsOn(c)),
      group: "Nodes",
      toggle: haGroupsToggle,
    });
  }
  return rows;
}

/**
 * optionRows are what can be set on a cluster after it was created. more are the rows of settings
 * whose dialogs live elsewhere, with views of their own or the Scale dialog's, after logs.
 */
export function optionRows<A extends string = never>(
  c: Cluster,
  offered: Offered,
  more: OptionRow<A>[] = [],
): OptionRow<OptionAction | A>[] {
  const headlamp = hostedValue(c.variables["headlamp"]);
  const monitoring = hostedValue(c.variables["monitoring"]);
  const sends = alertingText(alertingOf(c.variables["monitoring"]));
  const rancher = rancherValue(c.variables["rancher"]);
  const upgrades = upgradePolicy(c.variables["upgrades"]);
  const cis = c.variables["cis"] === true;
  const podSecurity = enforced(podSecurityOf(c.variables["podSecurity"]), cis);
  const talos: OptionRow[] =
    c.distribution === "talos"
      ? [
          {
            label: "Talos release",
            help: "The Talos version on the nodes",
            value: talosOf(c),
            group: "Nodes",
            action: "talos",
            button: "Upgrade",
            name: "Talos",
          },
        ]
      : [];
  const rows: OptionRow<OptionAction | A>[] = [
    ...nodeOSRows(c, offered),
    ...talos,
    {
      label: "Address families",
      help: "Which IP versions pods and services use",
      value: familyLabels[choiceOf(record(c.variables["network"])["ipFamilies"])],
      group: "Network",
      note: "Fixed at creation",
    },
    {
      label: "Pod network",
      help: "The network plugin that connects pods",
      value: clusterCNI(text(c.variables["cni"]), c.distribution),
      group: "Network",
      note: "Fixed at creation",
    },
    {
      label: "Load balancer",
      help: "Gives each LoadBalancer service an address",
      value: loadBalancerText(loadBalancerOf(c.variables["loadBalancer"]), c.distribution),
      group: "Network",
      action: "loadBalancer",
      name: "the load balancer",
    },
    {
      label: "CIS hardening",
      help: "Stricter node and pod settings from the CIS benchmark",
      value: cisText(cis),
      group: "Security",
      form: { on: cis, lock: cis ? "Cannot be switched off" : undefined, edit: false },
      action: "cis",
      name: "CIS hardening",
    },
    {
      label: "Node customisation",
      help: "Extra files and settings applied to every node",
      value: nodeCustomisationText(nodeCustomisationOf(c.variables["nodeCustomisation"])),
      group: "Nodes",
      action: "nodeCustomisation",
      name: "node customisation",
    },
    {
      label: "Placement",
      help: "Which Proxmox VE nodes may run its VMs",
      value: placeText(placeOf(texts(c.variables["allowedNodes"]))),
      group: "Nodes",
      action: "placement",
      name: "placement",
    },
    {
      label: "Wait for node",
      help: "How long to wait for a lost Proxmox VE node",
      value: graceText(graceOf(c.variables[graceVariable])),
      group: "Nodes",
      action: "hostOutage",
      name: "the wait for the node",
    },
    {
      label: "VM ID range",
      help: "The VM IDs new machines may take",
      value: vmIDRangeText(vmIDRangeOf(c.variables[vmIDVariable]), ""),
      group: "Nodes",
      action: "vmIDRange",
      name: "the VM ID range",
    },
    ...offeredRows(c, offered),
    {
      label: "Headlamp",
      help: "A web dashboard for the cluster",
      value: headlampText(headlamp.enabled === true, headlamp.hostname, headlamp.access === "view"),
      group: "Add-ons",
      form: { on: headlamp.enabled === true, off: { variables: { headlamp: { enabled: false } } } },
      action: "headlamp",
      name: "Headlamp",
    },
    {
      label: "Monitoring",
      help: "Metrics, dashboards and alerts for the cluster",
      value:
        monitoring.enabled === true
          ? `On${filled(monitoring.hostname) ? `, Grafana at ${monitoring.hostname}` : ""}${sends === "" ? "" : `, sends to ${sends}`}`
          : "Off",
      group: "Add-ons",
      form: {
        on: monitoring.enabled === true,
        offNote: logsOf(c.variables["logs"]).enabled
          ? "Logs switch off too. The volumes of Loki, Prometheus and Alertmanager stay."
          : "The volumes of Prometheus and Alertmanager stay.",
        // Logs are read in monitoring's Grafana, so they go with it.
        off: {
          variables: {
            monitoring: { enabled: false },
            ...(logsOf(c.variables["logs"]).enabled
              ? { logs: { ...record(c.variables["logs"]), enabled: false } }
              : {}),
          },
        },
      },
      action: "monitoring",
      name: "monitoring",
    },
    {
      label: "Logs",
      help: "Collects the cluster's logs and keeps them for days",
      value: logsText(logsOf(c.variables["logs"])),
      group: "Add-ons",
      form: {
        on: logsOf(c.variables["logs"]).enabled,
        lock: monitoring.enabled === true || logsOf(c.variables["logs"]).enabled ? undefined : logsNeedMonitoring,
        off: { variables: { logs: { ...record(c.variables["logs"]), enabled: false } } },
      },
      action: "logs",
      name: "logs",
    },
    ...more,
    {
      label: "Certificates",
      help: "Issues TLS certificates for the cluster's services",
      value: certificatesText(certificatesOf(c.variables["certificates"])),
      group: "Add-ons",
      form: {
        on: certificatesOf(c.variables["certificates"]).enabled,
        off: { variables: { certificates: { ...record(c.variables["certificates"]), enabled: false } } },
      },
      action: "certificates",
      name: "certificates",
    },
    {
      label: "Pod security",
      help: "Which pods Kubernetes refuses to run",
      value: podSecurityText(podSecurity),
      group: "Security",
      action: "podSecurity",
      name: "pod security",
    },
    {
      label: "Namespace labels",
      help: "Labels added to every namespace Kubehenge creates",
      value: labelsText(labelsOf(c.variables["namespaceLabels"])),
      group: "Security",
      action: "namespaceLabels",
      name: "namespace labels",
    },
    {
      label: "Istio",
      help: "A service mesh without sidecars",
      value: istioText(istioOn(c)),
      group: "Add-ons",
      toggle: istioToggle,
    },
  ];
  if (runsCilium(c)) {
    rows.push({
      label: "Cluster Mesh",
      help: "Joins this pod network to another cluster's",
      value: meshText(c),
      group: "Network",
      form: { on: meshOf(c.variables["clusterMesh"]).enabled, off: { variables: { clusterMesh: { enabled: false } } } },
      action: "clusterMesh",
      name: "Cluster Mesh",
    });
  }
  rows.push(
    {
      label: "Rancher",
      help: "The Rancher console, installed in the cluster",
      value: rancherText(rancher),
      group: "Add-ons",
      toggle: rancherToggle,
      // Installed by the wizard, it can only be uninstalled.
      ...(rancher.install === true ? { action: "rancher" as const, button: "Uninstall", name: "Rancher" } : {}),
    },
    {
      label: "GitOps",
      help: "Keeps the cluster in sync with a Git repository",
      value: gitOpsText(gitOpsOf(c.variables["gitops"])),
      group: "Add-ons",
      form: {
        on: gitOpsOf(c.variables["gitops"]).engine !== "",
        off: { variables: { gitops: { ...record(c.variables["gitops"]), enabled: false } } },
      },
      action: "gitops",
      name: "GitOps",
    },
    {
      label: "Egress proxy",
      help: "Sends outbound traffic through a proxy",
      value: egressText(egressOf(c.variables["egressProxy"]), offered.managementProxy ?? true),
      group: "Network",
      action: "egressProxy",
      name: "the egress proxy",
    },
    {
      label: "Registry mirrors",
      help: "Pulls images from your registry, not the internet",
      value: mirrorsText(mirrorsOf(c.variables["registryMirrors"])),
      group: "Network",
      action: "registryMirrors",
      name: "the registry mirrors",
    },
    {
      label: "Trusted CAs",
      help: "Certificate authorities the nodes trust besides the defaults",
      value: trustedText(trustedOf(c.variables["trustedCAs"])),
      group: "Network",
      action: "trustedCAs",
      name: "the trusted CAs",
    },
    ...(takesReleaseMirror(c)
      ? [
          {
            label: "Release mirror",
            help: "Where nodes fetch Kubernetes releases from",
            value: releaseMirrorText(releaseMirrorOf(c.variables["releaseMirror"]), offered.releaseMirror),
            group: "Network" as const,
            action: "releaseMirror" as const,
            name: "the release mirror",
          },
        ]
      : []),
    {
      label: "Firewall",
      help: "Proxmox VE firewall rules for the cluster's VMs",
      value: clusterFirewallText(c),
      group: "Network",
      toggle: firewallToggle,
      action: "firewall",
      name: "the firewall",
    },
    {
      label: "Automatic upgrades",
      help: "Moves the cluster to new versions on a schedule",
      value: describe(inZone(upgrades, offered.zone), refreshesNodes(upgrades), c.distribution),
      group: "Maintenance",
      action: "upgrades",
      name: "automatic upgrades",
    },
  );
  if ("etcd" in c.variables) {
    rows.push({
      label: "etcd",
      help: "How large the control plane's database may grow",
      value: etcdText(etcdQuotaOf(c.variables["etcd"])),
      group: "Maintenance",
      action: "etcd",
      name: "the etcd database limit",
    });
  }
  if ("oidc" in c.variables) {
    const hosts = providers(c).map((p) => (URL.canParse(p.issuerURL) ? new URL(p.issuerURL).host : p.issuerURL));
    rows.push({
      label: "Identity providers",
      help: "Single sign-on providers the cluster trusts",
      value: hosts.length > 0 ? hosts.join(", ") : "None",
      group: "Security",
      action: "oidc",
      name: "identity providers",
    });
  }
  return rows;
}

/** backupsRows is the Options view's row of a cluster's backups, where its class offers them. */
export function backupsRows(c: Cluster, offered: boolean): OptionRow<"backups">[] {
  const b = backupsOf(c.variables["backups"]);
  if (!b.enabled && !offered) {
    return [];
  }
  return [
    {
      label: "Backups",
      help: "Scheduled backups of the cluster and its volumes",
      value: backupsText(b),
      group: "Maintenance",
      form: {
        on: b.enabled,
        offNote: "Removes Velero. Backups stay in the target.",
        off: { variables: { backups: { ...b, enabled: false } } },
      },
      action: "backups",
      name: "backups",
    },
  ];
}

/**
 * Options lists what can be set on a cluster after it was created: a section list and a filter
 * beside the settings, each with its switch or its Edit button, and what a staged change sets it to.
 * more makes the rows of the settings whose dialogs live elsewhere, for the cluster as it is and as
 * staged.
 */
export function Options<A extends string = never>({
  cluster: c,
  staged,
  can,
  onEdit,
  more,
  // OptionDialog takes the options only, which is all a view without extra rows ever opens.
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion
  Form = OptionDialog as ComponentType<{ cluster: Cluster; action: OptionAction | A; onClose: () => void }>,
}: {
  cluster: Cluster;
  staged?: Cluster | undefined;
  can: boolean;
  onEdit: (a: OptionAction | A) => void;
  more?: (c: Cluster) => OptionRow<A>[];
  /** The dialog of an action, shown under its row for an on or off setting. */
  Form?: ComponentType<{ cluster: Cluster; action: OptionAction | A; onClose: () => void }>;
}): JSX.Element {
  const [active, setActive] = useState<string>();
  const [open, setOpen] = useState<{ label: string; action: OptionAction | A; on: boolean }>();
  const offered = useOffered(c);
  const talos = useTalosReleases(c.distribution === "talos");
  const nothingNewer =
    talos !== undefined && !filled(talos.error) && talosTargets(talosOf(c), offeredReleases(talos)).length === 0;
  const rows = optionRows(c, offered, more?.(c));
  const talosRow = rows.find((r) => r.action === "talos");
  if (talosRow !== undefined && nothingNewer) {
    talosRow.off = "No newer release";
  }
  const after = staged === undefined ? [] : optionRows(staged, offered, more?.(staged));
  const [query, setQuery] = useState("");
  const wanted = query.trim().toLowerCase();
  const groups = optionGroups
    .map((group) => ({
      group,
      listed: rows.filter(
        (r) =>
          r.group === group &&
          (wanted === "" || [r.label, r.help ?? "", r.value].some((t) => t.toLowerCase().includes(wanted))),
      ),
    }))
    .filter((g) => rows.some((r) => r.group === g.group));
  const found = groups.reduce((n, g) => n + g.listed.length, 0);
  return (
    <div className="options-view">
      <div className="options-side">
        <label className="filter">
          Filter options
          <input
            type="search"
            value={query}
            placeholder="Name or value"
            onChange={(e) => setQuery(e.target.value)}
            spellCheck={false}
          />
        </label>
        <nav aria-label="Option groups" hidden={found === 0}>
          {groups.map(({ group, listed }) => (
            <button
              key={group}
              type="button"
              className="side-link"
              disabled={listed.length === 0}
              aria-current={active === group ? "true" : undefined}
              onClick={() => {
                setActive(group);
                document.querySelector(`#options-${group}`)?.scrollIntoView({ block: "start" });
              }}
            >
              {group} <span className="count">{listed.length}</span>
            </button>
          ))}
        </nav>
      </div>
      <div className="option-groups">
        <output className="visually-hidden">{`${String(found)} options`}</output>
        {found === 0 && <p className="muted">No option matches</p>}
        {groups.map(
          ({ group, listed }) =>
            listed.length > 0 && (
              <div key={group} id={`options-${group}`} className="box scroll">
                <table className="grid options">
                  <caption>{group}</caption>
                  <tbody>
                    {listed.map((row) => (
                      <Fragment key={row.label}>
                        <OptionLine
                          row={row}
                          after={afterOf(after.find((r) => r.label === row.label))}
                          at={{
                            cluster: c,
                            staged,
                            can,
                            onEdit,
                            inline: (a, on) => setOpen({ label: row.label, action: a, on }),
                          }}
                        />
                        {open?.label === row.label && (
                          <tr className="inline-row">
                            <td colSpan={3}>
                              <InlineForm value={{ on: open.on }}>
                                <Form cluster={c} action={open.action} onClose={() => setOpen(undefined)} />
                              </InlineForm>
                            </td>
                          </tr>
                        )}
                      </Fragment>
                    ))}
                  </tbody>
                </table>
              </div>
            ),
        )}
      </div>
    </div>
  );
}

const afterOf = (r: OptionRow<string> | undefined): After | undefined =>
  r === undefined ? undefined : { value: r.value, on: r.form?.on, off: r.form?.off };

// Where an option's row is shown: the cluster as it is and as staged, and whether the user may change it.
interface RowAt<A extends string> {
  cluster: Cluster;
  staged: Cluster | undefined;
  can: boolean;
  onEdit: (a: A) => void;
  /** Opens the form of an on or off setting under its row, set to on or off. */
  inline: (a: A, on: boolean) => void;
}

// RowRead is a row's read while it has not answered: its loading look, or its error with a retry.
function RowRead({ read }: { read: Once<unknown> }): JSX.Element {
  return read.error === undefined ? <Skeleton rows={1} /> : <ReadError read={read} />;
}

// stateOf splits the On or Off a value starts with from what follows it.
function stateOf(value: string): { word: "On" | "Off" | undefined; rest: string } {
  const m = /^(?<word>On|Off)(?:,\s*(?<rest>.*))?$/u.exec(value);
  if (m?.groups?.["word"] === undefined) {
    return { word: undefined, rest: value };
  }
  const rest = m.groups["rest"] ?? "";
  return { word: m.groups["word"] === "On" ? "On" : "Off", rest: rest.charAt(0).toUpperCase() + rest.slice(1) };
}

const stay = (): void => {
  // A toggle has no dialog to close: its row shows what it staged.
};

// switchNote is what keeps a setting from being turned on, or what turning it on brings.
function switchNote(toggle: Toggle, on: boolean, was: boolean): string | undefined {
  if (toggle.problem !== undefined && !on) {
    return toggle.problem;
  }
  return on && !was ? toggle.consequence : undefined;
}

// sameSwitches tells whether a switch setting stands as the cluster has it. A switch left out is off,
// so a key set to false and a key left out are the same.
function sameSwitches(a: unknown, b: unknown): boolean {
  // A bare false can mean off or the default on, so only the keys inside a setting count as switches.
  // A setting never set has no switches on, as one that is an empty object.
  const [left, right] = [a ?? (typeof b === "object" ? {} : a), b ?? (typeof a === "object" ? {} : b)];
  if (typeof left !== "object" || typeof right !== "object" || left === null || right === null) {
    return left === right;
  }
  const lit = (v: unknown): unknown => {
    if (v === false) {
      return undefined;
    }
    if (typeof v === "object" && v !== null && !Array.isArray(v)) {
      return Object.fromEntries(
        Object.entries(v)
          .filter(([, x]) => x !== false && x !== undefined)
          .toSorted(([k], [l]) => k.localeCompare(l))
          .map(([k, x]) => [k, lit(x)]),
      );
    }
    return v;
  };
  return JSON.stringify(lit(left)) === JSON.stringify(lit(right));
}

// useFormSwitch is the switch of a setting that needs input when on. Switched off, it stages the
// change at once. A change staged from the row's own state undoes by switching back.
function useFormSwitch<A extends string>(
  { form, action }: OptionRow<A>,
  after: After | undefined,
  at: RowAt<A>,
): { flip: (stagedOn: boolean) => void; undo: (() => void) | undefined } {
  const { send } = useChange(at.cluster, stay);
  const staging = useStaging();
  const names = Object.keys(form?.off?.variables ?? {});
  const undo = (): void => {
    void (async () => {
      try {
        await Promise.all(names.map(async (name) => staging?.remove(name)));
      } catch {
        // The bar shows its own error.
      }
    })();
  };
  const flip = (stagedOn: boolean): void => {
    if (form === undefined || action === undefined) {
      return;
    }
    if (stagedOn) {
      const off = form.on ? (after?.off ?? form.off) : undefined;
      if (off === undefined) {
        undo();
      } else {
        void send(off);
      }
    } else if (form.on) {
      undo();
    } else {
      at.inline(action, true);
    }
  };
  return { flip, undo: names.length > 0 ? undo : undefined };
}

// useSwitch stages a toggle's change with the page's other changes. Switched back to what the
// cluster runs, the setting leaves the plan.
function useSwitch<A extends string>(
  toggle: Toggle | undefined,
  { cluster: c, staged }: RowAt<A>,
): { on: boolean; planned: boolean; busy: boolean; error: string | undefined; flip: () => void } {
  const { busy, error, send } = useChange(c, stay);
  const staging = useStaging();
  const from = staged ?? c;
  const on = toggle?.on(from) ?? false;
  const flip = (): void => {
    if (toggle === undefined) {
      return;
    }
    const req = toggle.request(from, !on);
    const [name] = Object.keys(req.variables ?? {});
    if (name === undefined) {
      return;
    }
    const back = toggle.exact === true ? on !== toggle.on(c) : sameSwitches(req.variables?.[name], c.variables[name]);
    if (staging !== null && back) {
      void (async () => {
        try {
          await staging.remove(name);
        } catch {
          // The bar shows its own error.
        }
      })();
      return;
    }
    void send(req);
  };
  return { on, planned: toggle !== undefined && on !== toggle.on(c), busy, error, flip };
}

const onDetail = (shown: { word: unknown; rest: string }, whole: string): string =>
  shown.word === undefined ? whole : shown.rest;

// optionShown is what a row's state and value cells say: the On or Off, and what stands after it.
function optionShown(
  { toggle, form }: Pick<OptionRow, "toggle" | "form">,
  { value, after }: { value: string; after: After | undefined },
  on: boolean,
): { stagedValue: boolean; word: "On" | "Off" | undefined; detail: string } {
  const stagedValue = toggle === undefined && after !== undefined && after.value !== value;
  const shown = stateOf(stagedValue ? after.value : value);
  if (form !== undefined) {
    const formOn = after?.on ?? form.on;
    return {
      stagedValue,
      word: formOn ? "On" : "Off",
      detail: formOn ? onDetail(shown, stagedValue ? after.value : value) : "",
    };
  }
  if (toggle === undefined) {
    return { stagedValue, word: shown.word, detail: shown.rest };
  }
  return { stagedValue, word: on ? "On" : "Off", detail: shown.word === undefined ? value : shown.rest };
}

type Switch = ReturnType<typeof useSwitch>;

/** A row as staged: what it reads, whether it is on, and the change that would switch it off. */
interface After {
  value: string;
  on: boolean | undefined;
  off: ChangeRequest | undefined;
}

function OptionLine<A extends string>({
  row,
  after,
  at,
}: {
  row: OptionRow<A>;
  after: After | undefined;
  at: RowAt<A>;
}): JSX.Element {
  const { label, help, value, toggle, read } = row;
  const sw = useSwitch(toggle, at);
  const formSwitch = useFormSwitch(row, after, at);
  const { stagedValue, word, detail } = optionShown(row, { value, after }, sw.on);
  return (
    <tr>
      {/* The help button is not part of the row's name: a reader hears the label alone. */}
      <th scope="row" aria-label={label}>
        {label}
        {help !== undefined && <Info about={label}>{help}</Info>}
      </th>
      <td className="option-state">
        {read === undefined && <OptionState row={row} at={at} sw={sw} word={word} formFlip={formSwitch.flip} />}
      </td>
      <td className="option-value">
        <div className="option-body">
          {read === undefined ? (
            <OptionBody
              row={row}
              at={at}
              sw={sw}
              detail={detail}
              stagedValue={stagedValue}
              undoForm={formSwitch.undo}
              offNote={after?.on === false ? row.form?.offNote : undefined}
            />
          ) : (
            <RowRead read={read} />
          )}
        </div>
      </td>
    </tr>
  );
}

function OptionState<A extends string>({
  row: { label, toggle, form, action },
  at,
  sw: { on, busy, flip },
  word,
  formFlip,
}: {
  row: OptionRow<A>;
  at: RowAt<A>;
  sw: Switch;
  word: "On" | "Off" | undefined;
  formFlip: (on: boolean) => void;
}): JSX.Element {
  const holds = on ? toggle?.holds?.(at.staged ?? at.cluster) : toggle?.problem;
  const formOn = word === "On";
  return (
    <>
      {form !== undefined && action !== undefined && (
        <GateButton
          className="switch"
          switchOn={formOn}
          disabled={!at.can}
          reason={form.lock ?? at.cluster.blocked?.["options"]?.why}
          ariaLabel={label}
          onClick={() => formFlip(formOn)}
        >
          <span className="switch-thumb" aria-hidden="true" />
        </GateButton>
      )}
      {toggle !== undefined && (
        <GateButton
          className="switch"
          switchOn={on}
          disabled={!at.can || busy}
          reason={holds ?? at.cluster.blocked?.["options"]?.why}
          ariaLabel={label}
          onClick={flip}
        >
          <span className="switch-thumb" aria-hidden="true" />
        </GateButton>
      )}
      {word !== undefined && <span className={`state state-${word.toLowerCase()}`}>{word}</span>}
    </>
  );
}

// OptionEdit is a row's Edit button: off with its reason beside it when the setting is fixed or blocked.
function OptionEdit<A extends string>({
  row: { label, note, off, action, button = "Edit", name = label, toggle, form },
  at,
  on,
}: {
  row: OptionRow<A>;
  at: RowAt<A>;
  on: boolean;
}): JSX.Element | null {
  if (action === undefined) {
    return note !== undefined && form === undefined ? (
      <GateButton disabled reason={note} quiet ariaLabel={`Edit ${name}`}>
        Edit
      </GateButton>
    ) : null;
  }
  const shown = form === undefined ? toggle === undefined || on : form.on && form.edit !== false;
  return shown ? (
    <GateButton
      disabled={!at.can}
      reason={off ?? at.cluster.blocked?.["options"]?.why}
      quiet={off !== undefined}
      ariaLabel={`${button} ${name}`}
      onClick={() => (form === undefined ? at.onEdit(action) : at.inline(action, true))}
    >
      {button}
    </GateButton>
  ) : null;
}

function OptionBody<A extends string>({
  row,
  at,
  sw: { on, planned, busy, error, flip },
  detail,
  stagedValue,
  undoForm,
  offNote,
}: {
  row: OptionRow<A>;
  at: RowAt<A>;
  sw: Switch;
  detail: string;
  stagedValue: boolean;
  undoForm: (() => void) | undefined;
  offNote: string | undefined;
}): JSX.Element {
  const { note, off, toggle } = row;
  const hint = note ?? off ?? offNote ?? (toggle && switchNote(toggle, on, toggle.on(at.cluster)));
  return (
    <>
      <span className="option-text">{detail}</span>
      {(planned || stagedValue) && <span className="staged-value">Planned</span>}
      {(planned || (stagedValue && undoForm !== undefined)) && (
        <button type="button" disabled={!at.can || busy} onClick={planned ? flip : undoForm}>
          Undo
        </button>
      )}
      <OptionEdit row={row} at={at} on={on} />
      {hint !== undefined && <div className="hint option-hint">{hint}</div>}
      {error !== undefined && (
        <span className="field-error" role="alert">
          {error}
        </span>
      )}
    </>
  );
}

// fipsOutOfReach says a node OS in FIPS mode needs a pod network the cluster, fixed at creation, does not run.
const fipsOutOfReach = (o: NodeOSChoice, c: Cluster): boolean => {
  const { cni } = c.variables;
  return o.fips === true && typeof cni === "string" && cni !== fipsCNI;
};

// movableOSes tells whether a node OS other than the running one can be moved to.
const movableOSes = (oses: NodeOSChoice[], c: Cluster): boolean => {
  const running = c.nodeOS === undefined ? "" : nodeOSKey(c.nodeOS);
  return oses.some((o) => nodeOSKey(o) !== running && movable(o, c));
};

// A node OS the cluster can move to: released, with a template of it built, and in FIPS mode only on Canal.
const movable = (o: NodeOSChoice, c: Cluster): boolean =>
  choosable(o) && !filled(o.noTemplate) && !fipsOutOfReach(o, c);

// nodeOSNote says why a node OS cannot be moved to, or else what it asks of the nodes' CPUs.
function nodeOSNote(o: NodeOSChoice, oses: NodeOSChoice[], c: Cluster): string | undefined {
  if (filled(o.unreleased)) {
    return sentence(o.unreleased);
  }
  if (fipsOutOfReach(o, c)) {
    return "Needs Canal as the pod network";
  }
  return filled(o.noTemplate) ? sentence(o.noTemplate) : cpuNote(o, oses);
}

function NodeOSDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const read = useClasses();
  return (
    <ReadDialog title="Edit node OS" read={read} onClose={onClose}>
      {(classes) => (
        <NodeOSForm cluster={c} oses={classes.find((x) => x.name === c.class)?.nodeOSes ?? []} onClose={onClose} />
      )}
    </ReadDialog>
  );
}

function NodeOSForm({
  cluster: c,
  oses,
  onClose,
}: {
  cluster: Cluster;
  oses: NodeOSChoice[];
  onClose: () => void;
}): JSX.Element {
  const running = c.nodeOS === undefined ? "" : nodeOSKey(c.nodeOS);
  const [chosen, setChosen] = useState(running);
  const { busy, error, send } = useChange(c, onClose);
  const group = useId();
  const os = findNodeOS(oses, chosen);
  const alternatives = movableOSes(oses, c);
  return (
    <Dialog
      title="Edit node OS"
      onClose={onClose}
      onSubmit={() => {
        if (os !== undefined) {
          void send({ variables: { nodeOS: nodeOSRef(os) } });
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={chosen === running} problem={os === undefined || !movable(os, c)}>
            {stageLabel}
          </Submit>
        </>
      }
      consequence={alternatives ? "Replaces every node, one at a time." : undefined}
    >
      <div role="radiogroup" aria-label="Node OS">
        {oses.map((o, i) => {
          const key = nodeOSKey(o);
          const note = key === running ? undefined : nodeOSNote(o, oses, c);
          const noteId = `${group}-${i}`;
          return (
            <Fragment key={key}>
              <label className="check">
                <input
                  type="radio"
                  name={group}
                  checked={chosen === key}
                  disabled={key !== running && !movable(o, c)}
                  aria-describedby={note === undefined ? undefined : noteId}
                  onChange={() => setChosen(key)}
                />{" "}
                {o.title}
                {key === running && " (running)"}
              </label>
              {note !== undefined && (
                <p className="hint" id={noteId}>
                  {note}
                </p>
              )}
            </Fragment>
          );
        })}
      </div>
      <ErrorBox message={error} />
    </Dialog>
  );
}

// providers are the cluster's own, every one: one with a broken issuer stays, for the dialog to
// flag, so that saving never drops one unseen.
const providers = (c: Cluster): OIDCProvider[] => oidcProviders(c.variables["oidc"]);

function OIDCDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const [value, setValue] = useState<OIDCProvider[]>(providers(c));
  const { busy, error, send } = useChange(c, onClose);
  const open = oidcProblems(value);
  const changed = JSON.stringify(cleanProviders(value)) !== JSON.stringify(cleanProviders(providers(c)));
  return (
    <Dialog
      title="Edit identity providers"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { oidc: cleanProviders(value) } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={open.length > 0}>
            {stageLabel}
          </Submit>
        </>
      }
      consequence="Replaces the control-plane nodes, one at a time."
    >
      <OIDCProviders initial={value} fixed={!c.allowed.kubeconfig} onChange={setValue} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

const shownPods = 10;

// usePodSecurityCheck reads which running pods the restricted level would refuse. Undefined while it reads.
function usePodSecurityCheck(c: Cluster, wanted: boolean): { check?: PodSecurityCheck; error?: string } {
  const [result, setResult] = useState<{ check?: PodSecurityCheck; error?: string }>({});
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      if (!wanted) {
        return;
      }
      try {
        const check = await api.podSecurityCheck(c.namespace, c.name);
        if (current) {
          setResult({ check });
        }
      } catch (err) {
        if (current) {
          setResult({ error: errorMessage(err) });
        }
      }
    }
    void load();
    return () => {
      current = false;
    };
  }, [c.namespace, c.name, wanted]);
  return result;
}

function PodSecurityCheckResult({ check }: { check: PodSecurityCheck }): JSX.Element {
  if (check.skipped !== undefined && check.skipped !== "") {
    return <p className="muted">{check.skipped}</p>;
  }
  const more = check.refused.length - shownPods;
  return (
    <div className="pod-check">
      <p className="muted">
        {check.truncated ? `${check.checked} pods checked, more exist` : `${check.checked} pods checked`}
      </p>
      {check.refused.length === 0 ? (
        <p>No running pod would be refused.</p>
      ) : (
        <>
          <p className="warning">
            {`${check.refused.length} running ${check.refused.length === 1 ? "pod" : "pods"} would be refused at the restricted level and could not start again.`}
          </p>
          <details>
            <summary>Pods</summary>
            <ul>
              {check.refused.slice(0, shownPods).map((p) => (
                <li key={`${p.namespace}/${p.name}`}>
                  <span className="id">{`${p.namespace}/${p.name}`}</span>
                  <div className="hint">{p.reasons}</div>
                </li>
              ))}
            </ul>
            {more > 0 && <p className="muted">{`and ${more} more`}</p>}
          </details>
        </>
      )}
    </div>
  );
}

function CISDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const cis = c.variables["cis"] === true;
  const inline = useInline();
  const [on, setOn] = useState(cis || inline !== null);
  const { check, error: checkError } = usePodSecurityCheck(c, !cis);
  const { busy, error, send } = useChange(c, onClose);
  return (
    <Dialog
      title="Edit CIS hardening"
      consequence={cis ? undefined : "Replaces every node, one at a time, and enforces the restricted level."}
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { cis: true } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={cis || !on}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      {inline === null && (
        <div className="check-row">
          <label className="check">
            <input
              type="checkbox"
              checked={on}
              disabled={cis}
              aria-describedby={cis ? "cis-dialog-note" : undefined}
              onChange={(e) => setOn(e.target.checked)}
            />{" "}
            CIS hardening
          </label>
          <Info about="CIS hardening">{cisInfo}</Info>
        </div>
      )}
      {cis ? (
        <p className="muted" id="cis-dialog-note">
          Cannot be switched off. Pod Security Admission, seccomp and RKE2's network policies stay until a rebuild.
        </p>
      ) : (
        <>
          {check === undefined && checkError === undefined && <p className="muted">Checking pods…</p>}
          {check !== undefined && <PodSecurityCheckResult check={check} />}
          <ErrorBox message={checkError} />
        </>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function PodSecurityDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const cis = c.variables["cis"] === true;
  const current = enforced(podSecurityOf(c.variables["podSecurity"]), cis);
  const [value, setValue] = useState(current);
  const { busy, error, send } = useChange(c, onClose);
  return (
    <Dialog
      title="Edit pod security"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { podSecurity: { admission: value.admission, kyverno: value.kyverno } } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={value.admission === current.admission && value.kyverno === current.kyverno}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <PodSecurityFields value={value} onChange={setValue} cis={cis} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

/** The add-ons switched on and off by an enabled flag, and served at a host name when one is set. */
const hostedAddons = {
  headlamp: {
    title: "Edit Headlamp",
    name: "Headlamp",
    install: "Install Headlamp",
    info: headlampHint,
    hostLabel: "Host name",
  },
  monitoring: {
    title: "Edit monitoring",
    name: "Monitoring",
    install: "Install monitoring",
    info: "Grafana's admin password: Secret kube-prometheus-stack-grafana in monitoring.",
    hostLabel: "Grafana host name",
  },
} as const;

type HostedAddon = keyof typeof hostedAddons;

interface HostedState {
  enabled: boolean;
  hostname: string;
  view: boolean;
  alerting: AlertingForm;
}

// hostedChange is the add-on's variable the dialog saves, and whether it differs from the held one.
// Settings of an add-on that is off go with it.
function hostedChange(
  addon: HostedAddon,
  current: HostedValue & { alerting: AlertingForm },
  state: HostedState,
): { value: Record<string, unknown>; changed: boolean } {
  const value: Record<string, unknown> = { enabled: state.enabled };
  if (!state.enabled) {
    return { value, changed: current.enabled === true };
  }
  if (state.hostname) {
    value["hostname"] = state.hostname;
    if (filled(current.tlsSecret)) {
      value["tlsSecret"] = current.tlsSecret;
    }
  }
  if (state.view) {
    value["access"] = "view";
  }
  const alerts = addon === "monitoring" ? alertingVariable(state.alerting) : {};
  Object.assign(value, alerts);
  const alertsChanged =
    JSON.stringify(alerts) !== JSON.stringify(addon === "monitoring" ? alertingVariable(current.alerting) : {});
  const changed =
    current.enabled !== true ||
    state.hostname !== (current.hostname ?? "") ||
    state.view !== (current.access === "view") ||
    alertsChanged;
  return { value, changed };
}

// MonitoringExtras are the monitoring dialog's alerting settings while it is on. Switched off, it
// says what stays.
function MonitoringExtras({
  cluster: c,
  switchedOff,
  withLogs,
  alerting,
  onAlerting,
}: {
  cluster: Cluster;
  switchedOff: boolean;
  withLogs: boolean;
  alerting: AlertingForm | undefined;
  onAlerting: (a: AlertingForm) => void;
}): JSX.Element {
  return (
    <>
      {alerting !== undefined && (
        <AlertingFields
          value={alerting}
          onChange={onAlerting}
          renderCredential={(purpose, label, keys) => (
            <CredentialField
              label={label}
              purpose={purpose}
              cluster={{ namespace: c.namespace, name: c.name }}
              keys={keys}
            />
          )}
        />
      )}
      {switchedOff && (
        <output className="warning notice">
          {withLogs ? "Logs switch off too. " : ""}
          {withLogs
            ? "The volumes of Loki, Prometheus and Alertmanager stay."
            : "The volumes of Prometheus and Alertmanager stay."}
        </output>
      )}
    </>
  );
}

function HostedAddonDialog({
  cluster: c,
  addon,
  onClose,
}: {
  cluster: Cluster;
  addon: HostedAddon;
  onClose: () => void;
}): JSX.Element {
  const words = hostedAddons[addon];
  const current = hostedValue(c.variables[addon]);
  const inline = useInline();
  const [enabled, setEnabled] = useState(inline?.on ?? current.enabled === true);
  const [hostname, setHostname] = useState(current.hostname ?? "");
  const [view, setView] = useState(current.access === "view");
  const { busy, error, send } = useChange(c, onClose);
  const heldAlerting = alertingOf(c.variables["monitoring"]);
  const [alerting, setAlerting] = useState(heldAlerting);
  const { value, changed } = hostedChange(
    addon,
    { ...current, alerting: heldAlerting },
    { enabled, hostname, view, alerting },
  );
  const hostProblem = enabled ? hostnameProblem(hostname) : undefined;
  const invalid =
    hostProblem !== undefined || (enabled && addon === "monitoring" && alertingProblem(alerting) !== undefined);
  // Logs are read in monitoring's Grafana, so they go with it.
  const heldLogs = record(c.variables["logs"]);
  const logsGo = addon === "monitoring" && !enabled && logsOf(heldLogs).enabled;
  return (
    <Dialog
      title={words.title}
      onClose={onClose}
      onSubmit={() => {
        void send({
          variables: logsGo ? { [addon]: value, logs: { ...heldLogs, enabled: false } } : { [addon]: value },
        });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={invalid}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      {inline === null && (
        <div className="check-row">
          <label className="check">
            <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> {words.install}
          </label>
          <Info about={words.name}>{words.info}</Info>
        </div>
      )}
      {enabled && (
        <Field label={`${words.hostLabel} (optional)`} error={hostProblem}>
          {(id) => (
            <input
              id={id}
              value={hostname}
              maxLength={maxDNSNameLength}
              onChange={(e) => setHostname(e.target.value.trim())}
            />
          )}
        </Field>
      )}
      {enabled && addon === "headlamp" && (
        <div className="check-row">
          <label className="check">
            <input type="checkbox" checked={view} onChange={(e) => setView(e.target.checked)} /> {headlampViewLabel}
          </label>
          <Info about={headlampViewLabel}>{headlampViewHint}</Info>
        </div>
      )}
      {addon === "monitoring" && (
        <MonitoringExtras
          cluster={c}
          switchedOff={!enabled && current.enabled === true}
          withLogs={logsGo}
          alerting={enabled ? alerting : undefined}
          onAlerting={setAlerting}
        />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function RancherDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element | null {
  // Changed as a whole, with whatever else the variable holds kept as it is.
  const held = record(c.variables["rancher"]);
  const current = rancherValue(held);
  const [typed, setTyped] = useState("");
  const { busy, error, send } = useChange(c, onClose);
  if (current.install === true) {
    return (
      <Dialog
        title="Uninstall Rancher"
        onClose={onClose}
        onSubmit={() => {
          void send({ variables: { rancher: { ...held, install: false } } });
        }}
        actions={
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="danger" disabled={busy || typed !== c.name}>
              Uninstall Rancher
            </button>
          </>
        }
      >
        <p>
          Deletes Rancher&apos;s settings, users and projects, and unregisters every cluster. The clusters keep running.
        </p>
        <Field label="Confirm name" hint={`Type ${c.name}.`}>
          {(id) => <input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" />}
        </Field>
        <ErrorBox message={error} />
      </Dialog>
    );
  }
  return null;
}
