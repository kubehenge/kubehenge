import { Fragment, useEffect, useId, useState, type JSX } from "react";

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
import { GateButton } from "./blocked";
import { CertificatesDialog, certificatesOf, certificatesText } from "./Certificates";
import { ClusterMeshDialog, meshText, runsCilium } from "./ClusterMesh";
import { UpgradesDialog, describe, inZone, refreshesNodes, upgradePolicy } from "./ClusterUpgrades";
import { CredentialField } from "./CredentialField";
import { csiOn, csiWith, snapshotsOn, useCSIOffer, useSnapshotsOffer } from "./CsiPlugin";
import { EgressDialog, egressOf, egressText, hasManagementProxy } from "./EgressProxy";
import { EtcdDialog, etcdQuotaOf, etcdText } from "./EtcdSize";
import { clusterFirewallText, FirewallDialog } from "./Firewall";
import { GitOpsDialog, gitOpsOf, gitOpsText } from "./GitOps";
import { HostOutageDialog, graceOf, graceText, graceVariable } from "./HostOutage";
import { LoadBalancerDialog, loadBalancerOf, loadBalancerText } from "./LoadBalancer";
import { LogsDialog, logsOf, logsText } from "./Logs";
import { labelsOf, labelsText } from "./namespace-labels";
import { NamespaceLabelsDialog } from "./NamespaceLabels";
import { choiceOf, familyLabels, hostnameProblem } from "./network";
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
  registerHint,
  registeredWithRancher,
  csiText,
  haGroupsText,
  snapshotsText,
  stageLabel,
  useChange,
  ReadDialog,
  siteZone,
  useClasses,
} from "./ui";
import { flag, record, text, texts } from "./values";
import { vmIDRangeOf, vmIDRangeText, vmIDVariable } from "./VmidRange";

/** What the Options view changes, each through a dialog of its own. */
export type OptionAction =
  | "nodeOS"
  | "placement"
  | "hostOutage"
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
  /** A setting that is on or off, turned on or off from its row instead of through a dialog. */
  toggle?: Toggle;
  /** The read the row waits on: shown, loading or failed with a retry, in place of its value. */
  read?: Once<unknown>;
}

/** The parts of the Options view, in their order. */
export const optionGroups = ["Nodes", "Network", "Storage", "Add-ons", "Security", "Maintenance"] as const;
export type OptionGroup = (typeof optionGroups)[number];

/** Toggle is a setting turned on or off from its row: it stages the change, as a dialog's Save does. */
export interface Toggle {
  on: (c: Cluster) => boolean;
  /** The change that switches it, from the cluster as staged so far. */
  request: (c: Cluster, on: boolean) => ChangeRequest;
  /** What keeps it from being switched on, when it is off. */
  problem?: string | undefined;
  /** What switching it on brings, shown while that is staged. */
  consequence?: string;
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

function rancherText(r: RancherValue): string {
  if (r.install === true) {
    return filled(r.hostname) ? `Installed at ${r.hostname}` : "Installed";
  }
  return r.register === false ? "Not registered" : registeredWithRancher;
}

// nodeOSRows is the node OS's row, for every cluster but a Talos one, whose nodes run Talos.
const nodeOSRows = (c: Cluster): OptionRow[] =>
  c.nodeOS
    ? [
        {
          label: "Node OS",
          help: "The operating system on every node",
          value: c.nodeOS.title,
          group: "Nodes",
          action: "nodeOS",
          name: "the node OS",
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
      group: "Storage",
      toggle: csiToggle(offered.csiProblem),
      ...(offered.csiRead && { read: offered.csiRead }),
    });
  }
  if (offered.snapshots || snapshotsOn(c) || offered.snapshotsRead) {
    rows.push({
      label: "Volume snapshots",
      help: "Lets pods snapshot their volumes",
      value: snapshotsText(snapshotsOn(c)),
      group: "Storage",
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
    ...nodeOSRows(c),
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
      note: "Fixed at creation",
    },
    ...offeredRows(c, offered),
    {
      label: "Headlamp",
      help: "A web dashboard for the cluster",
      value: headlampText(headlamp.enabled === true, headlamp.hostname, headlamp.access === "view"),
      group: "Add-ons",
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
      action: "monitoring",
      name: "monitoring",
    },
    {
      label: "Logs",
      help: "Collects the cluster's logs and keeps them for days",
      value: logsText(logsOf(c.variables["logs"])),
      group: "Add-ons",
      action: "logs",
      name: "logs",
    },
    ...more,
    {
      label: "Certificates",
      help: "Issues TLS certificates for the cluster's services",
      value: certificatesText(certificatesOf(c.variables["certificates"])),
      group: "Add-ons",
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
      action: "rancher",
      button: rancher.install === true ? "Uninstall" : "Edit",
      name: "Rancher",
    },
    {
      label: "GitOps",
      help: "Keeps the cluster in sync with a Git repository",
      value: gitOpsText(gitOpsOf(c.variables["gitops"])),
      group: "Add-ons",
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
      action: "backups",
      name: "backups",
    },
  ];
}

/**
 * Options lists what can be set on a cluster after it was created, each with its Edit button, and
 * what a staged change sets each to. more makes the rows of the settings whose dialogs live
 * elsewhere, for the cluster as it is and as staged.
 */
export function Options<A extends string = never>({
  cluster: c,
  staged,
  can,
  onEdit,
  more,
}: {
  cluster: Cluster;
  staged?: Cluster | undefined;
  can: boolean;
  onEdit: (a: OptionAction | A) => void;
  more?: (c: Cluster) => OptionRow<A>[];
}): JSX.Element {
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
  return (
    <div className="option-groups">
      {optionGroups.map((group) => {
        const listed = rows.filter((r) => r.group === group);
        return (
          listed.length > 0 && (
            <div key={group} className="box scroll">
              <table className="grid options">
                <caption>{group}</caption>
                <tbody>
                  {listed.map((row) => (
                    <OptionLine
                      key={row.label}
                      row={row}
                      after={after.find((r) => r.label === row.label)?.value}
                      at={{ cluster: c, staged, can, onEdit }}
                    />
                  ))}
                </tbody>
              </table>
            </div>
          )
        );
      })}
    </div>
  );
}

// Where an option's row is shown: the cluster as it is and as staged, and whether the user may change it.
interface RowAt<A extends string> {
  cluster: Cluster;
  staged: Cluster | undefined;
  can: boolean;
  onEdit: (a: A) => void;
}

// RowRead is a row's read while it has not answered: its loading look, or its error with a retry.
function RowRead({ read }: { read: Once<unknown> }): JSX.Element {
  return read.error === undefined ? <Skeleton rows={1} /> : <ReadError read={read} />;
}

// RowValue is a row's value, with what a staged change sets it to and what keeps a toggle from turning on.
function RowValue<A extends string>({
  value,
  toggle,
  after,
  at,
}: {
  value: string;
  toggle: Toggle | undefined;
  after: string | undefined;
  at: RowAt<A>;
}): JSX.Element {
  const note = toggle && switchNote(toggle, toggle.on(at.staged ?? at.cluster), toggle.on(at.cluster));
  return (
    <>
      {value}
      <StagedValue now={value} after={after} />
      {note !== undefined && <div className="hint">{note}</div>}
    </>
  );
}

function OptionLine<A extends string>({
  row: { label, help, value, note, off, action, button = "Edit", name = label, toggle, read },
  after,
  at,
}: {
  row: OptionRow<A>;
  after: string | undefined;
  at: RowAt<A>;
}): JSX.Element {
  const shown = note ?? off;
  return (
    <tr>
      {/* The help button is not part of the row's name: a reader hears the label alone. */}
      <th scope="row" aria-label={label}>
        {label}
        {help !== undefined && <Info about={label}>{help}</Info>}
      </th>
      <td>
        {read === undefined ? (
          <>
            <RowValue value={value} toggle={toggle} after={after} at={at} />
            {shown !== undefined && <div className="hint">{shown}</div>}
          </>
        ) : (
          <RowRead read={read} />
        )}
      </td>
      <td className="row-action">
        {read === undefined && toggle !== undefined && <ToggleButton toggle={toggle} label={label} at={at} />}
        {read === undefined && action !== undefined && (
          <GateButton
            disabled={!at.can}
            reason={off ?? at.cluster.blocked?.["options"]?.why}
            ariaLabel={`${button} ${name}`}
            onClick={() => at.onEdit(action)}
          >
            {button}
          </GateButton>
        )}
      </td>
    </tr>
  );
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

// ToggleButton turns a setting on or off, staged with the page's other changes.
function ToggleButton<A extends string>({
  toggle,
  label,
  at: { cluster: c, staged, can },
}: {
  toggle: Toggle;
  label: string;
  at: RowAt<A>;
}): JSX.Element {
  const { busy, error, send } = useChange(c, stay);
  const staging = useStaging();
  const from = staged ?? c;
  const on = toggle.on(from);
  const refused = toggle.problem !== undefined && !on;
  const verb = on ? "Turn off" : "Turn on";
  return (
    <>
      <GateButton
        disabled={!can || busy}
        reason={refused ? toggle.problem : c.blocked?.["options"]?.why}
        ariaLabel={`${verb} ${label}`}
        onClick={() => {
          const req = toggle.request(from, !on);
          const [name] = Object.keys(req.variables ?? {});
          // Back at what the cluster runs, the setting leaves the plan.
          if (staging !== null && name !== undefined && sameSwitches(req.variables?.[name], c.variables[name])) {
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
        }}
      >
        {verb}
      </GateButton>
      {error !== undefined && (
        <span className="field-error" role="alert">
          {error}
        </span>
      )}
    </>
  );
}

// StagedValue is what a staged change sets a setting to, where it sets it anew.
function StagedValue({ now, after }: { now: string; after: string | undefined }): JSX.Element | null {
  if (after === undefined || after === now) {
    return null;
  }
  return <span className="staged-value">Staged: {after}</span>;
}

// fipsOutOfReach says a node OS in FIPS mode needs a pod network the cluster, fixed at creation, does not run.
const fipsOutOfReach = (o: NodeOSChoice, c: Cluster): boolean => {
  const { cni } = c.variables;
  return o.fips === true && typeof cni === "string" && cni !== fipsCNI;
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
  const alternatives = oses.some((o) => nodeOSKey(o) !== running && movable(o, c));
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
          <button
            type="submit"
            className="primary"
            disabled={busy || chosen === running || os === undefined || !movable(os, c)}
          >
            {stageLabel}
          </button>
        </>
      }
    >
      {alternatives ? (
        <p className="muted">Replaces every node, one at a time.</p>
      ) : (
        <p className="muted">No other node OS can be used</p>
      )}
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
          <button type="submit" className="primary" disabled={busy || !changed || open.length > 0}>
            {stageLabel}
          </button>
        </>
      }
    >
      <p className="muted">Replaces the control-plane nodes, one at a time.</p>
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
          <p>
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
  const [on, setOn] = useState(cis);
  const { check, error: checkError } = usePodSecurityCheck(c, !cis);
  const { busy, error, send } = useChange(c, onClose);
  return (
    <Dialog
      title="Edit CIS hardening"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { cis: true } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || cis || !on}>
            {stageLabel}
          </button>
        </>
      }
    >
      <label className="check">
        <input
          type="checkbox"
          checked={on}
          disabled={cis}
          aria-describedby="cis-dialog-note"
          onChange={(e) => setOn(e.target.checked)}
        />{" "}
        CIS hardening
      </label>
      <Info about="CIS hardening">{cisInfo}</Info>
      {cis ? (
        <p className="muted" id="cis-dialog-note">
          Cannot be switched off. Pod Security Admission, seccomp and RKE2's network policies stay until a rebuild.
        </p>
      ) : (
        <>
          <p className="muted" id="cis-dialog-note">
            Switching this on replaces every node, one at a time, and enforces the restricted level.
          </p>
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
          <button
            type="submit"
            className="primary"
            disabled={busy || (value.admission === current.admission && value.kyverno === current.kyverno)}
          >
            {stageLabel}
          </button>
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
  const [enabled, setEnabled] = useState(current.enabled === true);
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
  const viewHint = useId();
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
          <button type="submit" className="primary" disabled={busy || !changed || invalid}>
            {stageLabel}
          </button>
        </>
      }
    >
      <label className="check">
        <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> {words.install}
      </label>
      <Info about={words.name}>{words.info}</Info>
      {enabled && (
        <Field label={words.hostLabel} hint="Optional, through the cluster's ingress" error={hostProblem}>
          {(id) => <input id={id} value={hostname} onChange={(e) => setHostname(e.target.value.trim())} />}
        </Field>
      )}
      {enabled && addon === "headlamp" && (
        <>
          <label className="check">
            <input
              type="checkbox"
              checked={view}
              aria-describedby={viewHint}
              onChange={(e) => setView(e.target.checked)}
            />{" "}
            {headlampViewLabel}
          </label>
          <p className="hint" id={viewHint}>
            {headlampViewHint}
          </p>
        </>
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

function RancherDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  // Changed as a whole, with whatever else the variable holds kept as it is.
  const held = record(c.variables["rancher"]);
  const current = rancherValue(held);
  const [register, setRegister] = useState(current.register !== false);
  const [typed, setTyped] = useState("");
  const { busy, error, send } = useChange(c, onClose);
  const hint = useId();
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
  return (
    <Dialog
      title="Edit Rancher"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { rancher: { ...held, register } } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || register === (current.register !== false)}>
            {stageLabel}
          </button>
        </>
      }
    >
      <label className="check">
        <input
          type="checkbox"
          checked={register}
          aria-describedby={hint}
          onChange={(e) => setRegister(e.target.checked)}
        />{" "}
        Register with Rancher
      </label>
      <div className="hint" id={hint}>
        {registerHint}
      </div>
      <ErrorBox message={error} />
    </Dialog>
  );
}
