import {
  Fragment,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type JSX,
  type ReactNode,
  type RefObject,
} from "react";

import { api, sendAgain } from "./api";
import { policyLabel, pollReleases } from "./ApplianceUpgrades";
import { targetSummary } from "./BackupTargets";
import { Reason, blockOf, GateButton, Submit } from "./blocked";
import { settingsApplied } from "./consequences";
import { DiscardDialog, useEditedPrompt } from "./Discard";
import { Snapshots, VolumeBox } from "./ManagementBackups";
import { ImportBox, TakeOver } from "./ManagementRecovery";
import { ManagementBehind } from "./ManagementUpgrade";
import { choiceOf, familiesOf, familyFieldLabel, familyLabels, hasFamily, type Family } from "./network";
import { silentNodes, unreachable, useProxmoxNodes } from "./offline-nodes";
import { RunStages, type Stage } from "./RunStages";
import { type SetupDraft, useSetupDraft } from "./setup-draft";
import { vmSize, AddressFields } from "./setup-fields-addresses";
import { ClusterFields } from "./setup-fields-clusters";
import { CompanyFields } from "./setup-fields-company";
import { DnsFields, NetworkDetailFields } from "./setup-fields-network";
import { PlacementFields } from "./setup-fields-placement";
import { EtcdRestoreConfirm, PassphraseFields, ServiceFields } from "./setup-fields-services";
import {
  type SetupForm,
  formatMirrors,
  formatChartMirrors,
  settings,
  refreshFields,
  switchedBackOn,
  formOf,
  allSetupSteps,
  type SetupStep,
  stepFields,
  advancedFields,
  siteCAFault,
  unreachableNode,
  firstSentence,
} from "./setup-form";
import { SectionNav, StepBar, type StepState } from "./SetupParts";
import type { Job, JobStage, ManagementSettings, TargetKeyChanges, SetupFindings, SetupStatus } from "./types";
import {
  dateTime,
  Detail,
  Dialog,
  ErrorBox,
  Field,
  Info,
  errorMessage,
  filled,
  passphraseShort,
  pollIdle,
  pollRunning,
  saveFile,
  Said,
  Status,
  usePoll,
  weekdayName,
  Skeleton,
  ReadError,
  useOpenAtTop,
  useStatePassphrase,
  logLines,
} from "./ui";
import { vmIDRangeOf, vmIDRangeText } from "./VmidRange";

import "./setup.css";

const msPerMinute = 60_000;

const scrollSlack = 4;

export function proxySummary(proxy: ManagementSettings["proxy"]): string {
  if (!proxy) {
    return "None";
  }
  if (!filled(proxy.user)) {
    return proxy.url;
  }
  return `${proxy.url}, user ${proxy.user}${proxy.passwordSet === true || filled(proxy.password) ? ", password set" : ""}`;
}

const running = (s: SetupStatus): s is SetupStatus & { job: Job } =>
  s.job !== undefined &&
  (s.job.state === "running" || (s.job.kind !== "remove" && s.job.state === "succeeded" && !s.ready));

export function Setup({ onReady }: { onReady?: () => void }): JSX.Element {
  const read = usePoll(api.setupStatus, (s) => (s && running(s) ? pollRunning : pollIdle));
  const { data: status, error, reload } = read;
  const [editing, setEditing] = useState(false);
  const ready = status?.ready;
  useEffect(() => {
    if (ready === true) {
      onReady?.();
    }
  }, [ready, onReady]);

  if (!status) {
    return (
      <section className="panel">
        <ReadError read={read} />
        {!filled(error) && <Skeleton rows={6} />}
      </section>
    );
  }
  if (!status.allowed) {
    return (
      <section className="signin-panel not-set-up">
        <h2>Not set up yet</h2>
        <p>
          Ask a Proxmox VE user with the Administrator role on the root path <code>/</code> to set it up.
        </p>
      </section>
    );
  }
  if (running(status)) {
    return <Progress job={status.job} />;
  }
  const reloaded = (): void => {
    void reload();
  };
  if (!editing && status.settings !== undefined && status.job?.state === "failed" && !status.job.stale) {
    return (
      <>
        <RestoreImported status={status} />
        <FailedSetup status={status} saved={status.settings} onEdit={() => setEditing(true)} onStarted={reloaded} />
      </>
    );
  }
  return (
    <>
      {status.settings !== undefined && <RestoreImported status={status} />}
      <SetupWizard status={status} onStarted={reloaded} />
    </>
  );
}

function RestoreImported({ status }: { status: SetupStatus }): JSX.Element | null {
  const { data } = usePoll(api.managementBackups, pollIdle);
  if (data?.settings === undefined && data?.volume === undefined) {
    return null;
  }
  return (
    <section className="panel setup-run">
      <div className="toolbar">
        <h2>Restore management cluster</h2>
      </div>
      {data.volume !== undefined && <VolumeBox volume={data.volume} sameHost={data.summary?.sameHost === true} />}
      {data.settings !== undefined && <Snapshots blocked={status.blocked} busy={status.busyClusters} />}
    </section>
  );
}

function FailedSetup({
  status,
  saved,
  onEdit,
  onStarted,
}: {
  status: SetupStatus;
  saved: ManagementSettings;
  onEdit: () => void;
  onStarted: () => void;
}): JSX.Element {
  const [retrying, setRetrying] = useState(false);
  return (
    <section className="panel setup-run">
      <div className="toolbar">
        <h2>Set up Kubehenge</h2>
      </div>
      <div className="pad">
        <LastRun
          status={status}
          manage={false}
          onTakenOver={onStarted}
          onRetry={() => setRetrying(true)}
          onEdit={onEdit}
        />
      </div>
      {retrying && (
        <ApplyDialog
          title="Retry setup"
          action="Retry"
          settings={saved}
          onClose={() => setRetrying(false)}
          onStarted={onStarted}
        />
      )}
    </section>
  );
}

export function ManagementCluster({
  status,
  reload,
  editing,
  onEditing: setEditing,
}: {
  status: SetupStatus;
  reload: () => Promise<void>;
  editing: boolean;
  onEditing: (editing: boolean) => void;
}): JSX.Element {
  const editHeading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (editing) {
      editHeading.current?.focus();
    }
  }, [editing]);
  if (running(status)) {
    return <Progress job={status.job} />;
  }
  const started = (): void => {
    setEditing(false);
    void reload();
  };
  if (editing || !status.settings) {
    return (
      <SetupWizard
        status={status}
        manage
        headingRef={editHeading}
        onStarted={started}
        onCancel={status.settings ? () => setEditing(false) : undefined}
      />
    );
  }
  return (
    <ManagedSummary status={status} settings={status.settings} onEdit={() => setEditing(true)} onStarted={started} />
  );
}

function FailedRun({
  job,
  when,
  onRetry,
  onEdit,
}: {
  job: Job;
  when: string;
  onRetry?: (() => void) | undefined;
  onEdit?: (() => void) | undefined;
}): JSX.Element {
  const log = job.log ?? [];
  return (
    <div className="error failure" role="alert">
      <div className="failure-head">
        <Status state="error" text={job.automatic === true ? "Automatic upgrade failed" : "Last run failed"} />
        <span className="release-time">{when}</span>
        {onRetry !== undefined && (
          <button type="button" className="primary" onClick={onRetry}>
            Retry
          </button>
        )}
        {onEdit !== undefined && (
          <button type="button" onClick={onEdit}>
            Edit settings
          </button>
        )}
      </div>
      {job.automatic === true && <p>It retries at the next upgrade hour.</p>}
      {(filled(job.error) || log.length > 0) && (
        <Detail>
          {filled(job.error) && <p>{job.error}</p>}
          {log.length > 0 && (
            <>
              <LogActions job={job} />
              <LogBox lines={log.slice(-logLines)} />
            </>
          )}
        </Detail>
      )}
    </div>
  );
}

function LastRun({
  status,
  manage,
  onTakenOver,
  onRetry,
  onEdit,
}: {
  status: SetupStatus;
  manage: boolean;
  onTakenOver: () => void;
  onRetry?: () => void;
  onEdit?: () => void;
}) {
  const { job } = status;
  if (!job) {
    return null;
  }
  const when = dateTime(job.finished ?? job.started);
  return (
    <>
      {filled(status.siteFault) && (
        <div className="error" role="alert">
          {status.siteFault}
        </div>
      )}
      {manage && job.state === "succeeded" && job.kind !== "remove" && (
        <p>
          <Status state="ok" text="Applied" />{" "}
          <span className="muted">
            {job.automatic === true ? `${when} by automatic upgrade` : `${when} by ${job.user}`}
          </span>
        </p>
      )}
      {job.state === "succeeded" && job.kind === "remove" && (
        <>
          <p className="muted">
            Management cluster removed {when} by {job.user}
          </p>
          {(job.leftBehind ?? []).map((line) => (
            <p key={line}>{line}</p>
          ))}
        </>
      )}
      {job.state === "failed" && job.stale && (
        <div className="error" role="alert">
          A newer state changed the management cluster. This appliance's state is from apply {job.stale.local}.
          <TakeOver stale={job.stale} onDone={onTakenOver} />
        </div>
      )}
      {job.state === "failed" && !job.stale && <FailedRun job={job} when={when} onRetry={onRetry} onEdit={onEdit} />}
    </>
  );
}

function refreshSummary(s: ManagementSettings): string {
  const f = refreshFields(s.templateRefresh);
  if (!f.refresh) {
    return "Off";
  }
  const disks = filled(f.refreshStorage) ? f.refreshStorage : (s.workloadDatastores[0] ?? "first cluster storage");
  const parts = [
    `${weekdayName(f.refreshWeekday)} ${f.refreshTime} ${filled(f.refreshTimeZone) ? f.refreshTimeZone : (s.timeZone ?? "UTC")}`,
    `on ${disks}`,
  ];
  if (f.creatorBuilds) {
    parts.push("creators may request builds");
  }
  if (!f.kubeadmPatches) {
    parts.push("no kubeadm patch builds");
  }
  return parts.join(", ");
}

const onOff = (on: boolean, detail = "On"): string => (on ? detail : "Off");

function optInRows(s: ManagementSettings): [string, string][] {
  return [
    ["Proxmox VE HA", onOff(s.proxmoxHA === true)],
    ["HA rule placements", onOff(s.offerHARules === true)],
    ["HA rule labels", onOff(s.clusterSysAudit !== false)],
    ["Nodes' boot logs", onOff(s.nodeBootLogs !== false)],
    ["kubectl changes", onOff(s.apiAuditLog !== false)],
  ];
}

function headlampRows(s: ManagementSettings): [string, string][] {
  return [
    ["Headlamp sign-in", onOff(s.headlampSignIn !== false, "On, as cluster-admin")],
    ["Headlamp actions", onOff(s.headlampActions !== false)],
  ];
}

const releaseMirrorSummary = (s: ManagementSettings): string => s.releaseMirror?.url ?? "GitHub";

function chartMirrorsSummary(s: ManagementSettings): string {
  const mirrors = s.chartRepositories?.mirrors;
  return mirrors ? formatChartMirrors(mirrors).split("\n").join(", ") : "None";
}

function placementRows(s: ManagementSettings): [string, string][] {
  return [
    ["Proxmox VE nodes", s.nodes.join(", ")],
    ["VM disks", s.vmDatastore],
    ["Talos image", s.imageDatastore],
    ["Cloud-init images", s.bootstrapDatastore],
  ];
}

function networkRows(s: ManagementSettings): [string, string][] {
  return [
    ["Bridge", s.vlan !== undefined && s.vlan > 0 ? `${s.bridge}, VLAN ${s.vlan}` : s.bridge],
    ...addressRows(s),
    ["DNS servers", s.dnsServers.join(", ")],
  ];
}

const noneOr = (items: string[] | undefined): string => (items && items.length > 0 ? items.join(", ") : "None");

const reviewed = (f: SetupForm): ManagementSettings =>
  f.restoreLeftOff ? { ...settings(f), etcdRestore: false } : settings(f);

function summaryGroups(
  s: ManagementSettings,
  applied: string | undefined,
  restores?: string,
): [string, [string, ReactNode][]][] {
  const groups: [string, [string, ReactNode][]][] = [
    ["Placement", placementRows(s)],
    [
      "Network",
      [
        ...networkRows(s),
        ["Nodes' time zone", s.timeZone ?? "UTC"],
        ["MTU", s.mtu !== undefined && s.mtu > 0 ? String(s.mtu) : "Bridge's"],
        ["Search domains", searchDomainsOf(s)],
        ["Time servers", timeServersOf(s)],
        ["VM ID range", s.workloadVMIDRange ? vmIDRangeText(vmIDRangeOf(s.workloadVMIDRange), "") : "Next free ID"],
        ["Registry mirrors", s.registryMirrors ? formatMirrors(s.registryMirrors).split("\n").join(", ") : "None"],
        ["Chart mirrors", chartMirrorsSummary(s)],
        ["Release mirror", releaseMirrorSummary(s)],
        ["Site CA", filled(s.siteCA ?? "") ? "Set" : "None"],
        ["Proxy", proxySummary(s.proxy)],
        ["Pod ranges", s.podSubnets?.join(", ") ?? "Automatic"],
        ["Service ranges", s.serviceSubnets?.join(", ") ?? "Automatic"],
      ],
    ],
    [
      "Clusters",
      [
        ["Cluster storages", s.workloadDatastores.join(", ")],
        ["Cluster bridges", s.workloadBridges.join(", ")],
        ["Template refresh", refreshSummary(s)],
      ],
    ],
    [
      "Services",
      [
        ...optInRows(s),
        ...headlampRows(s),
        ["Identity providers", noneOr(s.clusterOIDC?.map((p) => p.issuerURL))],
        [
          "Backup targets",
          s.backupTargets !== undefined && s.backupTargets.length > 0
            ? s.backupTargets.map((t) => targetSummary(t)).join(", ")
            : "None",
        ],
        ["etcd restores", restores ?? (s.etcdRestore === false ? "By hand" : "Guest agent")],
        ...(s.controllerImage === undefined
          ? []
          : [["Controller image", s.controllerImage] satisfies [string, string]]),
      ],
    ],
  ];
  if (applied !== undefined) {
    groups[0]?.[1].unshift(["Version", `Kubehenge ${applied}`]);
  }
  return groups;
}

export const pageRows = {
  proxmoxChoices: ["Cluster storages", "Cluster bridges", "VM ID range"],
  proxmoxOptions: ["Proxmox VE HA", "HA rule placements", "HA rule labels", "Nodes' boot logs"],
  naming: ["DNS servers", "Search domains", "Time servers", "Nodes' time zone"],
  company: ["Proxy", "Registry mirrors", "Chart mirrors", "Release mirror"],
  certificates: ["Site CA"],
  headlamp: ["Headlamp sign-in", "Headlamp actions"],
  activity: ["kubectl changes"],
  restores: ["etcd restores"],
  templates: ["Template refresh"],
  ownBox: ["Identity providers", "Backup targets"],
} as const;

const shownElsewhere: ReadonlySet<string> = new Set(Object.values(pageRows).flat());

export function settingRows(status: SetupStatus, names: readonly string[]): [string, ReactNode][] {
  if (status.settings === undefined) {
    return [];
  }
  const rows = new Map(summaryGroups(status.settings, undefined, restoresOff(status)).flatMap(([, r]) => r));
  return names.map((name): [string, ReactNode] => [name, rows.get(name)]);
}

export function extraNamespaceRows(status: SetupStatus): [string, ReactNode][] {
  const extra = status.settings?.extraClusterNamespaces ?? [];
  return extra.length === 0 ? [] : [["Cluster namespaces", ["clusters", ...extra].join(", ")]];
}

const managementGroups = (status: SetupStatus, s: ManagementSettings): ReturnType<typeof summaryGroups> =>
  summaryGroups(s, undefined, restoresOff(status))
    .map(([group, rows]): ReturnType<typeof summaryGroups>[number] => [
      group,
      rows.filter(([name]) => !shownElsewhere.has(name)),
    ])
    .filter(([, rows]) => rows.length > 0);

function SummaryGroups({ groups }: { groups: [string, [string, ReactNode][]][] }): JSX.Element {
  return (
    <>
      {groups.map(([group, rows]) => (
        <Fragment key={group}>
          <h4>{group}</h4>
          <dl className="summary">
            {rows.map(([k, v]) => (
              <Fragment key={k}>
                <dt>{k}</dt>
                <dd>{v}</dd>
              </Fragment>
            ))}
          </dl>
        </Fragment>
      ))}
    </>
  );
}

function stepStates(
  steps: readonly SetupStep[],
  index: number,
  problems: { seen: ReadonlySet<SetupStep>; in: (s: SetupStep) => boolean },
): StepState[] {
  return steps.map((s, i): StepState => {
    if (i === index) {
      return "current";
    }
    if (problems.seen.has(s) && problems.in(s)) {
      return "error";
    }
    return i < index && !problems.in(s) ? "done" : "todo";
  });
}

const lockedSteps = (steps: readonly SetupStep[], index: number, problemsIn: (s: SetupStep) => boolean): boolean[] =>
  steps.map((_, i) => i > index && steps.slice(0, i).some((p) => problemsIn(p)));

const stepAt = (steps: readonly SetupStep[], i: number, fallback: SetupStep): SetupStep => steps[i] ?? fallback;

const reviewRanges = (
  on: boolean,
  findings: SetupFindings | undefined,
): { pods: string[]; services: string[] } | undefined =>
  on ? { pods: findings?.podRanges ?? [], services: findings?.serviceRanges ?? [] } : undefined;

const withoutRanges = (found: SetupFindings | undefined): SetupFindings | undefined =>
  found === undefined
    ? undefined
    : {
        errors: found.errors,
        warnings: found.warnings,
        ...(found.missingRoots ? { missingRoots: found.missingRoots } : {}),
      };

function FindingsAt({
  review,
  inline,
  edit = false,
  onServices,
}: {
  review: ReturnType<typeof reviewLayout>;
  inline: boolean;
  edit?: boolean;
  onServices?: () => void;
}): JSX.Element | null {
  return review.inline === inline ? (
    <PreflightFindings findings={review.checks} edit={edit} onServices={onServices} />
  ) : null;
}

function reviewLayout(
  stepped: boolean,
  reviewing: boolean,
  findings: SetupFindings | undefined,
): { inline: boolean; checks: SetupFindings | undefined; ranges: ReturnType<typeof reviewRanges> } {
  const listed = reviewFindings(reviewing, stepped, findings);
  const inline = stepped && reviewing;
  return {
    inline,
    checks: withoutRanges(listed),
    ranges: reviewRanges(inline, findings),
  };
}

function chosenRanges(row: string, ranges: { pods: string[]; services: string[] } | undefined): string {
  if (row === "Pod ranges") {
    return ranges?.pods.join(", ") ?? "";
  }
  return row === "Service ranges" ? (ranges?.services.join(", ") ?? "") : "";
}

function SkipToReview({
  stepped,
  complete,
  following,
  steps,
  onGo,
}: {
  stepped: boolean;
  complete: boolean;
  following: SetupStep | undefined;
  steps: readonly SetupStep[];
  onGo: (step: SetupStep) => void;
}): ReactNode {
  const last = steps.at(-1);
  if (!stepped || !complete || following === undefined || last === undefined || following === last) {
    return null;
  }
  return (
    <button type="button" onClick={() => onGo(last)}>
      Skip to review
    </button>
  );
}

function ReviewRuns({ vm, count }: { vm: SetupStatus["managementVM"]; count: number }): JSX.Element {
  const { data } = usePoll(api.upgrades, pollReleases);
  return (
    <dl className="summary">
      {vm !== undefined && (
        <>
          <dt>Management VMs</dt>
          <dd>
            {count} × {vmSize(vm)}
          </dd>
        </>
      )}
      {data?.appliance === true && (
        <>
          <dt>Automatic upgrades</dt>
          <dd>{policyLabel(data.settings.policy, data.version)}</dd>
        </>
      )}
    </dl>
  );
}

function ReviewSettings({
  settings: s,
  ranges,
  onGo,
  children,
}: {
  children: ReactNode;
  settings: ManagementSettings;
  ranges?: { pods: string[]; services: string[] } | undefined;
  onGo: (step: SetupStep) => void;
}): JSX.Element {
  const base = settings(formOf());
  const defaults = new Map(
    summaryGroups(base, undefined).flatMap(([group, rows]) =>
      rows.map(([k, v]): [string, ReactNode] => [`${group}/${k}`, v]),
    ),
  );
  const all = summaryGroups(s, undefined);
  const follows: Record<string, string> = { "Cluster storages": "VM disks", "Cluster bridges": "Bridge" };
  const shownBefore = new Map(all.flatMap(([, rows]) => rows.map(([k, v]): [string, ReactNode] => [k, v])));
  const groups = all.map(([group, listed]) => ({
    group,
    rows: listed
      .filter(([k, v]) => follows[k] === undefined || shownBefore.get(follows[k]) !== v)
      .map(([k, v]) => {
        const found = chosenRanges(k, ranges);
        const shown = v === "Automatic" && found !== "" ? found : v;
        return { k, shown, kept: v === defaults.get(`${group}/${k}`) };
      }),
  }));
  const kept = groups.flatMap(({ rows }) => rows.filter((r) => r.kept));
  return (
    <>
      {groups.map(({ group, rows }) => {
        const own = rows.filter((r) => !r.kept);
        const step = allSetupSteps.find((x) => x === group);
        return own.length === 0 ? null : (
          <Fragment key={group}>
            <h4>
              {step === undefined ? (
                group
              ) : (
                <button type="button" className="summary-link" onClick={() => onGo(step)}>
                  {group}
                </button>
              )}
            </h4>
            <dl className="summary">
              {own.map(({ k, shown }) => (
                <Fragment key={k}>
                  <dt>{k}</dt>
                  <dd>{shown}</dd>
                </Fragment>
              ))}
            </dl>
          </Fragment>
        );
      })}
      {children}
      {kept.length > 0 && (
        <details className="advanced">
          <summary>Defaults</summary>
          <dl className="summary">
            {kept.map(({ k, shown }) => (
              <Fragment key={k}>
                <dt>{k}</dt>
                <dd>{shown}</dd>
              </Fragment>
            ))}
          </dl>
        </details>
      )}
    </>
  );
}

function restoresOff(status: SetupStatus): string | undefined {
  if (status.etcdRestoreLeftOff === true) {
    return "By hand, needs VM.GuestAgent.Unrestricted on /";
  }
  return status.etcdRestoreOff === true ? "By hand, on with the next apply" : undefined;
}

function ManagedSummary({
  status,
  settings: s,
  onEdit,
  onStarted,
}: {
  status: SetupStatus;
  settings: ManagementSettings;
  onEdit: () => void;
  onStarted: () => void;
}) {
  const [applying, setApplying] = useState(false);
  const applyBlock = blockOf(status.blocked, "apply");
  const applyWhy = applyBlock?.why;
  const groups = managementGroups(status, s);
  const cut = (useProxmoxNodes() ?? []).filter((n) => s.nodes.includes(n.node) && unreachable(n));
  const nodeWhy = cut.length === 0 ? undefined : silentNodes(cut);
  const againWhy = applyWhy ?? nodeWhy;
  return (
    <section className="panel">
      <div className="box">
        <ManagementBehind status={status} onStarted={onStarted} />
        <LastRun status={status} manage onTakenOver={onStarted} onRetry={() => setApplying(true)} />
        <div className="summary-head">
          <dl className="summary">
            {status.upgrade?.applied !== undefined && (
              <>
                <dt>Version</dt>
                <dd>Kubehenge {status.upgrade.applied}</dd>
              </>
            )}
            <dt>Nodes</dt>
            <dd>{s.nodes.join(", ")}</dd>
            <dt>API address</dt>
            <dd>{s.apiAddress}</dd>
          </dl>
          <div className="actions">
            <GateButton type="button" reason={applyWhy} onClick={onEdit}>
              Edit
            </GateButton>
            <GateButton type="button" reason={againWhy} onClick={() => setApplying(true)}>
              Apply again…
            </GateButton>
            <Info about="Apply again">
              Runs the saved settings again and brings the management cluster to this release.
            </Info>
            <Reason block={applyBlock ?? (nodeWhy === undefined ? undefined : { why: nodeWhy })} />
          </div>
        </div>
        <details className="detail settings-fold fold">
          <summary>All settings</summary>
          <SummaryGroups groups={groups} />
        </details>
      </div>
      {applying && (
        <ApplyDialog
          title="Apply settings again"
          action="Apply"
          settings={s}
          busy={status.busyClusters}
          onClose={() => setApplying(false)}
          onStarted={onStarted}
        >
          <p>Runs the saved settings again and brings the management cluster to this release. Clusters keep running.</p>
        </ApplyDialog>
      )}
    </section>
  );
}

function BusyClusters({ names }: { names?: string[] | undefined }): JSX.Element | null {
  return names !== undefined && names.length > 0 ? (
    <p className="warning">Busy clusters: {names.join(", ")}. This may disturb them.</p>
  ) : null;
}

const asSaved = (newest: ManagementSettings): ManagementSettings => newest;

export function ApplyDialog({
  title,
  action,
  settings: s,
  merge = asSaved,
  targetKeys,
  unchanged = false,
  busy: busyNames,
  onClose,
  onStarted,
  children,
}: {
  title: string;
  action: string;
  settings: ManagementSettings;
  merge?: ((newest: ManagementSettings) => ManagementSettings | undefined) | undefined;
  targetKeys?: TargetKeyChanges | undefined;
  busy?: string[] | undefined;
  unchanged?: boolean;
  onClose: () => void;
  onStarted: () => void;
  children?: ReactNode;
}): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const short = ask && passphraseShort(passphrase);
  const apply = async (): Promise<void> => {
    if (short) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const started = await sendAgain(async () => {
        const { settings: newest = s, settingsStamp } = await api.setupStatus();
        const next = merge(newest);
        if (next === undefined) {
          return false;
        }
        await api.setup(next, passphrase, { stamp: settingsStamp, targetKeys });
        return true;
      });
      if (started) {
        onStarted();
      } else {
        setBusy(false);
      }
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={title}
      onClose={onClose}
      onSubmit={() => {
        void apply();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || short || unchanged}>
            {action}
          </button>
        </>
      }
    >
      <BusyClusters names={busyNames} />
      {children}
      <p className="muted">Takes 10 to 20 minutes.</p>
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function elapsed(started: string, now = Date.now()): string {
  const minutes = Math.max(0, Math.floor((now - new Date(started).getTime()) / msPerMinute));
  if (minutes < 1) {
    return "under a minute";
  }
  return minutes === 1 ? "1 minute" : `${minutes} minutes`;
}

export const logFileName = (job: Job): string => `${job.kind ?? "apply"}-${job.started.replaceAll(":", "-")}.log`;

function LogActions({ job }: { job: Job }): JSX.Element {
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState<string>();
  const text = async (): Promise<string> => {
    let whole = job;
    if (job.lines !== undefined) {
      const status = await api.wholeRunLog();
      if (status.job?.started === job.started) {
        whole = status.job;
      }
    }
    return `${(whole.log ?? []).join("\n")}\n`;
  };
  const blob = async (): Promise<Blob> => new Blob([await text()], { type: "text/plain" });
  const copy = async (): Promise<void> => {
    setError(undefined);
    const log = text();
    const asBlob = async (): Promise<Blob> => new Blob([await log], { type: "text/plain" });
    try {
      // Safari takes the clipboard only at the click, so the item gets the text as a promise.
      if (typeof ClipboardItem === "undefined") {
        await navigator.clipboard.writeText(await log);
      } else {
        const item = asBlob();
        await Promise.all([item, navigator.clipboard.write([new ClipboardItem({ "text/plain": item })])]);
      }
      setCopied(true);
    } catch {
      try {
        await log;
        setError("Log not copied. Download it instead.");
      } catch (err) {
        setError(errorMessage(err));
      }
    }
  };
  const download = async (): Promise<void> => {
    setError(undefined);
    try {
      saveFile(await blob(), logFileName(job));
    } catch (err) {
      setError(errorMessage(err));
    }
  };
  return (
    <>
      <div className="actions">
        <button
          type="button"
          onClick={() => {
            void copy();
          }}
        >
          {copied ? "Copied" : "Copy log"}
        </button>
        <button
          type="button"
          onClick={() => {
            void download();
          }}
        >
          Download log
        </button>
      </div>
      {error !== undefined && (
        <div className="error" role="alert">
          {error}
        </div>
      )}
    </>
  );
}

function CancelRun({ job }: { job: Job }): JSX.Element {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const cancel = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.cancelManagement();
      setAsking(false);
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <>
      <button type="button" disabled={busy} onClick={() => setAsking(true)}>
        {busy ? "Cancelling…" : "Cancel"}
      </button>
      {asking && (
        <Dialog
          title={job.kind === "remove" ? "Cancel the removal?" : "Cancel the apply?"}
          onClose={() => setAsking(false)}
          onSubmit={() => {
            void cancel();
          }}
          actions={
            <>
              <button type="button" onClick={() => setAsking(false)}>
                Keep running
              </button>
              <button type="submit" className="danger" disabled={busy}>
                Cancel run
              </button>
            </>
          }
        >
          <p>The run stops once its current step is saved. Apply again to carry on.</p>
          <ErrorBox message={error} />
        </Dialog>
      )}
    </>
  );
}

function stageOf(s: JobStage): Stage {
  const stage: Stage = { name: s.name, state: s.state };
  if (s.total !== undefined && s.total > 0) {
    const waits = s.awaits === undefined ? "" : `, ${s.awaits}`;
    stage.note = `${s.done ?? 0} of ${s.total}${waits}`;
  }
  return stage;
}

function LogBox({ lines }: { lines: string[] }): JSX.Element {
  const box = useRef<HTMLPreElement>(null);
  const atEnd = useRef(true);
  useLayoutEffect(() => {
    const b = box.current;
    const toEnd = (): void => {
      if (b && atEnd.current) {
        b.scrollTop = b.scrollHeight;
      }
    };
    toEnd();
    // A box inside closed details has no height until they open.
    const fold = b?.closest("details");
    fold?.addEventListener("toggle", toEnd);
    return () => fold?.removeEventListener("toggle", toEnd);
  });
  return (
    <pre
      ref={box}
      className="confirm log"
      // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- a log that scrolls takes the focus so the keyboard can read it in every browser
      role="region"
      // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- same
      tabIndex={0}
      aria-label="Log"
      onScroll={(e) => {
        const b = e.currentTarget;
        atEnd.current = b.scrollTop + b.clientHeight >= b.scrollHeight - scrollSlack;
      }}
    >
      {lines.join("\n")}
    </pre>
  );
}

function Progress({ job }: { job: Job }): JSX.Element {
  const log = job.log ?? [];
  return (
    <section className="panel setup-run">
      <div className="toolbar">
        <h2>{job.kind === "remove" ? "Removing the management cluster" : "Applying the management cluster"}</h2>
        <span className="spacer" />
        <span className="muted">
          {job.automatic === true ? "Started automatically" : `Started by ${job.user}`} {elapsed(job.started)} ago
        </span>
        <CancelRun job={job} />
      </div>
      <div className="pad" aria-live="polite">
        <RunStages label="Steps" stages={(job.stages ?? []).map((s) => stageOf(s))} />
        {(job.stages ?? []).length === 0 && <p className="muted">Starting…</p>}
      </div>
      <details className="detail progress-log">
        <summary>Log</summary>
        {job.lines !== undefined && (
          <p className="muted">
            Last {log.length} of {job.lines} lines
          </p>
        )}
        <LogActions job={job} />
        <LogBox lines={log} />
      </details>
    </section>
  );
}

export function addressRows(s: ManagementSettings): [string, string][] {
  const families = choiceOf(s.ipFamilies);
  const v4 = hasFamily(families, "IPv4");
  const v6 = hasFamily(families, "IPv6");
  const label = (plain: string, family: Family): string => familyFieldLabel(plain, family, familiesOf(families).length);
  const rows: [string, string | undefined][] = [
    ["Address families", families === "ipv4" ? undefined : familyLabels[families]],
    [label("Node addresses", "IPv4"), v4 ? s.nodeAddresses.join(", ") : undefined],
    [label("Node addresses", "IPv6"), v6 ? (s.nodeAddressesIPv6 ?? []).join(", ") : undefined],
    ["API address", s.apiAddress],
    [label("Gateway", "IPv4"), v4 ? s.gateway : undefined],
    [label("Gateway", "IPv6"), v6 ? s.gatewayIPv6 : undefined],
  ];
  return rows.filter((r): r is [string, string] => r[1] !== undefined);
}

function RestoreOffer({ status, onImported }: { status: SetupStatus; onImported: () => void }): ReactNode {
  return status.settings === undefined ? <ImportBox onImported={onImported} /> : null;
}

function firstStep(stepped: boolean, status: SetupStatus): SetupStep {
  return stepped && status.settings !== undefined && status.passphrase !== true ? "Review" : "Placement";
}

function CreateHint({ show, id }: { show: boolean; id: string }): JSX.Element | null {
  return show ? (
    <p id={id} className="hint">
      Fix the errors above to create.
    </p>
  ) : null;
}

function ManageHeading({
  manage,
  id,
  headingRef,
  status,
}: {
  manage: boolean;
  id: string;
  headingRef: RefObject<HTMLHeadingElement | null> | undefined;
  status: SetupStatus;
}): JSX.Element | null {
  if (!manage) {
    return null;
  }
  return (
    <h3 id={id} className="visually-hidden" ref={headingRef} tabIndex={-1}>
      {status.settings ? "Edit settings" : "Management cluster"}
    </h3>
  );
}

function ManageSections({
  headingId,
  steps,
  bad,
  fields,
}: {
  headingId: string;
  steps: readonly SetupStep[];
  bad: (s: SetupStep) => boolean;
  fields: Record<SetupStep, ReactNode>;
}): JSX.Element {
  useEffect(() => {
    const at = window.location.hash.slice(1);
    if (at !== "") {
      const named = CSS.escape(at);
      document.querySelector(`#${named}, .setup-section[aria-label="${named}"]`)?.scrollIntoView({ block: "start" });
    }
  }, []);
  return (
    <div className="setup-body">
      <SectionNav sections={steps.map((s) => ({ id: sectionId(headingId, s), label: s, bad: bad(s) }))} />
      <div className="setup-sections">
        {steps.map((s) => (
          <section key={s} id={sectionId(headingId, s)} className="setup-section" aria-label={s}>
            <h4>{s}</h4>
            {fields[s]}
          </section>
        ))}
      </div>
    </div>
  );
}

function SetupWizard({
  status,
  manage = false,
  headingRef,
  onStarted,
  onCancel,
}: {
  status: SetupStatus;
  manage?: boolean;
  headingRef?: RefObject<HTMLHeadingElement | null>;
  onStarted: () => void;
  onCancel?: (() => void) | undefined;
}): JSX.Element {
  const draft = useSetupDraft(status, manage);
  const { setupSteps, problemsIn, byField, shown, findings, complete, error } = draft;
  const [busy, setBusy] = useState(false);
  const stepped = !manage;
  const [step, setStep] = useState<SetupStep>(() => firstStep(stepped, status));
  const [askingRestore, setAskingRestore] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const wizardRef = useRef<HTMLFormElement>(null);
  const stepHeadingRef = useRef<HTMLHeadingElement>(null);
  const stepsRef = useRef<HTMLElement>(null);
  const headingId = useId();
  useOpenAtTop(step, stepsRef, stepHeadingRef);
  const discard = useEditedPrompt(draft.typed, manage);

  const index = setupSteps.indexOf(step);
  const following = setupSteps[index + 1];
  const previous = setupSteps[index - 1];
  const reviewing = complete && (!stepped || following === undefined);
  const blocked = stopsRun(reviewing, findings);
  const blockedId = useId();
  const applyProblem = applyProblemOf(
    blocked ? findings?.errors[0] : undefined,
    setupSteps.some((s) => stepFields[s].some((k) => shown(k) !== undefined)),
  );
  const [confirming, setConfirming] = useState(false);
  const start = async (): Promise<void> => {
    setBusy(true);
    draft.setError(undefined);
    try {
      await api.setup(switchedBackOn(draft.effective, status.settings), draft.typed.passphrase, {
        stamp: draft.stamp.current,
      });
      discard.finish();
      draft.forgetPassphrase();
      onStarted();
    } catch (err) {
      draft.setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const reveal = (steps: readonly SetupStep[]): void => {
    draft.attempt(steps);
    if (Object.values(advancedFields).some((ks) => ks.some((k) => byField[k] !== undefined))) {
      setAdvancedOpen(true);
    }
    requestAnimationFrame(() => wizardRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
  };
  const submit = (): void => {
    if (busy || blocked) {
      return;
    }
    if (stepped && following !== undefined) {
      if (problemsIn(step)) {
        reveal([step]);
      } else {
        setStep(following);
      }
      return;
    }
    const wrong = setupSteps.find((s) => problemsIn(s));
    if (wrong === undefined) {
      if (manage) {
        setConfirming(true);
      } else {
        void start();
      }
      return;
    }
    if (stepped) {
      setStep(wrong);
    }
    reveal(setupSteps);
  };
  const review = reviewLayout(stepped, reviewing, findings);
  const fields = setupFields(draft, {
    advancedOpen,
    ranges: review.ranges,
    handleAdvanced: setAdvancedOpen,
    handleGo: setStep,
    handleAskRestore: () => setAskingRestore(true),
  });

  return (
    <section className="panel" aria-labelledby={headingId}>
      {!manage && (
        <div className="toolbar">
          <h2 id={headingId}>Set up Kubehenge</h2>
          <RestoreOffer status={status} onImported={onStarted} />
        </div>
      )}
      <form
        className={manage ? "box setup-manage" : "wizard setup"}
        ref={wizardRef}
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        <ManageHeading manage={manage} id={headingId} headingRef={headingRef} status={status} />
        <LastRun status={status} manage={manage} onTakenOver={onStarted} />
        {stepped ? (
          <>
            <StepBar
              steps={setupSteps}
              navRef={stepsRef}
              states={stepStates(setupSteps, index, { seen: draft.attempted, in: problemsIn })}
              locked={lockedSteps(setupSteps, index, problemsIn)}
              onGo={(i) => setStep(stepAt(setupSteps, i, step))}
            />
            <h3 ref={stepHeadingRef} tabIndex={-1} className="visually-hidden">
              {step}
            </h3>
            <FindingsAt review={review} inline onServices={() => setStep("Services")} />
            {fields[step]}
          </>
        ) : (
          <ManageSections headingId={headingId} steps={setupSteps} bad={problemsIn} fields={fields} />
        )}
        <FindingsAt review={review} inline={false} edit={manage} />
        <ErrorBox message={error} focus />
        <div className={stepped ? "actions" : "actions actions-sticky"}>
          <CreateHint show={blocked && !manage} id={blockedId} />
          {onCancel && (
            <button type="button" onClick={onCancel}>
              Cancel
            </button>
          )}
          {previous !== undefined && (
            <button type="button" onClick={() => setStep(previous)}>
              Back
            </button>
          )}
          <SkipToReview stepped={stepped} complete={complete} following={following} steps={setupSteps} onGo={setStep} />
          <SetupSubmit
            manage={manage}
            busy={busy}
            blocked={blocked}
            blockedId={blockedId}
            problem={applyProblem}
            label={submitLabel(manage, following === undefined)}
          />
        </div>
      </form>
      <EtcdRestoreConfirm
        open={askingRestore}
        onClose={() => setAskingRestore(false)}
        onConfirm={() => {
          draft.set("etcdRestore", true);
          setAskingRestore(false);
        }}
      />
      <DiscardDialog discard={discard} title="Discard changes" />
      {confirming && (
        <Dialog
          title="Apply management cluster"
          onClose={() => setConfirming(false)}
          onSubmit={() => {
            setConfirming(false);
            void start();
          }}
          actions={
            <>
              <button type="button" onClick={() => setConfirming(false)}>
                Cancel
              </button>
              <button type="submit" className="primary">
                Apply
              </button>
            </>
          }
        >
          <BusyClusters names={status.busyClusters} />
          <p>{settingsApplied}</p>
          <p className="muted">Takes 10 to 20 minutes.</p>
        </Dialog>
      )}
    </section>
  );
}

const sectionId = (formId: string, step: SetupStep): string => `${formId.replaceAll(":", "")}-${step}`;

const searchDomainsOf = (s: ManagementSettings): string => s.searchDomains?.join(", ") ?? "None";

const timeServersOf = (s: ManagementSettings): string => s.timeServers?.join(", ") ?? "Talos defaults";

const withoutSiteCAFaults = (findings: SetupFindings | undefined): SetupFindings | undefined =>
  findings === undefined
    ? undefined
    : {
        ...findings,
        errors: findings.errors.filter((e) => !e.startsWith(siteCAFault) && !unreachableNode.test(e)),
      };

const reviewFindings = (
  reviewing: boolean,
  stepped: boolean,
  findings: SetupFindings | undefined,
): SetupFindings | undefined => {
  if (!reviewing) {
    return undefined;
  }
  return stepped ? findings : withoutSiteCAFaults(findings);
};

const stopsRun = (reviewing: boolean, findings: SetupFindings | undefined): boolean =>
  reviewing && (findings?.errors.length ?? 0) > 0;

export function PreflightFindings({
  findings,
  edit = false,
  onServices,
}: {
  findings: SetupFindings | undefined;
  edit?: boolean;
  onServices?: (() => void) | undefined;
}): JSX.Element | null {
  if (findings === undefined) {
    return null;
  }
  const pods = findings.podRanges ?? [];
  const services = findings.serviceRanges ?? [];
  return (
    <>
      {(pods.length > 0 || services.length > 0) && (
        <dl className="summary findings-ranges">
          <dt>Pod ranges</dt>
          <dd className="mono">{pods.join(", ")}</dd>
          <dt>Service ranges</dt>
          <dd className="mono">{services.join(", ")}</dd>
        </dl>
      )}
      {findings.errors.length > 0 && (
        <ul className="health-short findings findings-errors" role="alert" aria-label="Errors">
          {findings.errors.map((m) => (
            <li key={m}>
              <Said text={m} />
            </li>
          ))}
        </ul>
      )}
      {findings.warnings.length > 0 && (
        <>
          <ul className="warning warning-lines findings-warnings" aria-label="Warnings">
            {findings.warnings.map((m) => (
              <li key={m}>
                <Said text={m} />
                {onServices !== undefined && m.includes("lose every backup") && (
                  <>
                    {" "}
                    <button type="button" className="summary-link" onClick={onServices}>
                      Services
                    </button>
                  </>
                )}
              </li>
            ))}
          </ul>
          {!edit && <p className="muted">Warnings do not stop setup.</p>}
        </>
      )}
    </>
  );
}

const applyProblemOf = (stop: string | undefined, shownProblem: boolean): string | undefined => {
  if (stop !== undefined) {
    return firstSentence(stop).replace(/\s*\([^)]*\)/u, "") || "Fix the errors above to apply.";
  }
  return shownProblem ? "Fix what is marked above." : undefined;
};

function SetupSubmit({
  manage,
  busy,
  blocked,
  blockedId,
  problem,
  label,
}: {
  manage: boolean;
  busy: boolean;
  blocked: boolean;
  blockedId: string;
  problem: string | undefined;
  label: string;
}): JSX.Element {
  if (manage) {
    return (
      <Submit busy={busy} problem={problem}>
        {label}
      </Submit>
    );
  }
  return (
    <button type="submit" className="primary" disabled={busy || blocked} aria-describedby={blockedId}>
      {label}
    </button>
  );
}

const submitLabel = (manage: boolean, last: boolean): string => {
  if (manage) {
    return "Apply";
  }
  return last ? "Create management cluster" : "Next";
};

function setupFields(
  draft: SetupDraft,
  view: {
    advancedOpen: boolean;
    ranges: { pods: string[]; services: string[] } | undefined;
    handleAdvanced: (open: boolean) => void;
    handleGo: (step: SetupStep) => void;
    handleAskRestore: () => void;
  },
): Record<SetupStep, ReactNode> {
  return {
    Placement: <PlacementFields draft={draft} advancedOpen={view.advancedOpen} />,
    Network: (
      <>
        <AddressFields draft={draft} />
        <DnsFields draft={draft} />
        <NetworkDetailFields draft={draft} advancedOpen={view.advancedOpen} onAdvanced={view.handleAdvanced} />
        <CompanyFields draft={draft} />
      </>
    ),
    Clusters: <ClusterFields draft={draft} />,
    Services: <ServiceFields draft={draft} onAskRestore={view.handleAskRestore} />,
    Passphrase: <PassphraseFields form={draft.form} set={draft.set} shown={draft.shown} />,
    Review: (
      <ReviewSettings settings={reviewed(draft.effective)} ranges={view.ranges} onGo={view.handleGo}>
        <ReviewRuns vm={draft.status.managementVM} count={draft.nodeCount} />
      </ReviewSettings>
    ),
  };
}
