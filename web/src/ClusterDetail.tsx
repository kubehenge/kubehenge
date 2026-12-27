import { Suspense, lazy, useEffect, useState, type JSX } from "react";

import { ClusterActivity } from "./Activity";
import { AddonChangesWaiting, AddonConflict } from "./AddonChanges";
import { AddPoolDialog } from "./AddPool";
import { api } from "./api";
import { ReadOnlyMark } from "./AssistantAccess";
import type { MarkedCluster } from "./assistants-api";
import { AutoscalerDialog, ScaleDialog, autoscalerText, poolText } from "./Autoscaling";
import { BackupsDialog, BackupsView, backupsOf, useClassTargets } from "./Backups";
import { GateButton, Reason, Submit, headerActions, ownBlock, reasonOf } from "./blocked";
import { saveCA } from "./Certificates";
import {
  attentionFix,
  backsUp,
  clusterActions,
  clusterPath,
  headlampURL,
  views,
  type Intent,
  type View,
} from "./cluster-paths";
import { ClusterActions } from "./ClusterActions";
import { OptionDialog, Options, backupsRows, type OptionAction, type OptionRow } from "./ClusterOptions";
import { upgradePolicy } from "./ClusterUpgrades";
import { clusterDeleted } from "./consequences";
import { Deleting } from "./Deletion";
import { EtcdSizeView } from "./EtcdSize";
import { EtcdSnapshotsDialog, EtcdSnapshotsView, etcdSnapshotsOf, etcdSnapshotsRows } from "./EtcdSnapshots";
import { ClusterStatus, PodsNote, faultsOf, fleetKey, noConnection, rollingOut, useFleet } from "./fleet";
import { useClusterChanges } from "./live";
import { Machines, Placement } from "./Machines";
import { nodeOSKey } from "./node-os";
import { poolLabel } from "./pool-machine";
import { Pools } from "./Pools";
import { QuorumLost, RecoveryState, RollStalled } from "./Recovery";
import { Countdown } from "./request-card";
import { delayedWords } from "./request-words";
import { Link, navigate, useQuery } from "./router";
import { RunsProgress } from "./RunPage";
import { useListedRun } from "./Runs";
import { SilenceLine, SilenceMenu } from "./silence";
import { DroppedNote, StagedBar, StagingProvider } from "./Staging";
import { useStaging } from "./staging-context";
import { TalosFailure, TalosRows, runsKubernetes, useTalosReleases } from "./Talos";
import type { Block, Cluster, ClusterBackups, FleetHealth, Machine, Severity, Versions } from "./types";
import {
  dateTime,
  Detail,
  Dialog,
  ErrorBox,
  Toast,
  ReadError,
  ReadSection,
  Status,
  Field,
  distributionName,
  shortVersion,
  errorMessage,
  filled,
  pollCache,
  pollIdle,
  scheduleTime,
  siteZone,
  bundleName,
  onlyChanging,
  saveFile,
  settled,
  stageLabel,
  useChange,
  usePoll,
  HealthSkeleton,
  Skeleton,
  Views,
  age,
  cpuText,
  memoryText,
} from "./ui";
import { ChecksList, ScaleChecks, useChecks, usePlan } from "./Upgrade";
import { noUpgrade, templatesPath, upgradeTargets, versionKey, versionsAsked } from "./upgrade-offer";

type Action =
  | "scale"
  | "upgrade"
  | "pause"
  | "delete"
  | "backups"
  | "etcdSnapshots"
  | "autoscaler"
  | "addPool"
  | OptionAction;

const saveConfig = async (c: Cluster, kind: "kubeconfig" | "talosconfig"): Promise<void> => {
  const file = kind === "kubeconfig" ? api.kubeconfig(c.namespace, c.name) : api.talosconfig(c.namespace, c.name);
  saveFile(await file, `${c.name}.${kind}`);
};

function SavedNote({ text }: { text: string | undefined }): JSX.Element | null {
  return text === undefined ? null : <output className="muted toast">{text}</output>;
}

// configSaved is the note on a saved config: the file holds admin rights.
const configSaved = (kind: "kubeconfig" | "talosconfig"): string =>
  `${kind === "kubeconfig" ? "Kubeconfig" : "Talosconfig"} saved. It gives admin access.`;

/**
 * useIntent starts what the address asks for once its cluster has loaded, and takes the ask out of
 * the address, so going back or reloading does not start it again. An action the user may not
 * start is dropped, and so is the cluster shown until the one the address names has loaded.
 */
function useIntent(
  c: Cluster | undefined,
  named: { namespace: string; name: string },
  start: (c: Cluster, intent: Intent) => void,
): void {
  const intent = useQuery("do");
  useEffect(() => {
    if (c?.namespace !== named.namespace || c.name !== named.name || intent === null) {
      return;
    }
    const rest = new URLSearchParams(window.location.search);
    rest.delete("do");
    navigate(rest.size > 0 ? `${window.location.pathname}?${rest.toString()}` : window.location.pathname, true);
    const offered = clusterActions(c).find((a) => a.intent === intent);
    if (offered !== undefined && offered.blocked === undefined) {
      start(c, offered.intent);
    }
  }, [c, named.namespace, named.name, intent, start]);
}

// A cluster on its way somewhere is looked at more often than a settled one.
const pollChanging = 5000;

const httpNotFound = 404;

const clusterCache = pollCache<Cluster>();

// The health view is the largest, and fetched once the cluster's page has drawn, so the page does
// not wait for it and it is there when its tab or a warning is clicked.
const loadHealth = async (): Promise<unknown> => import("./Health");
const HealthView = lazy(async () => {
  const m = await import("./Health");
  return { default: m.HealthView };
});

// headlampOf is the cluster's page in the shared Headlamp, when one runs and can reach the cluster.
function headlampOf(port: number | undefined, c: Cluster): string | undefined {
  return port !== undefined && port > 0 && filled(c.headlamp) && c.available
    ? headlampURL(port, c.headlamp)
    : undefined;
}

const poolName = (pool: string): string => pool.replace(/^\/pool\//u, "");

interface TabBadge {
  shown: string;
  state: "error" | "warning";
  /** What a screen reader says after the tab's name. */
  text: string;
}

// tabBadges marks the views that hold something to look at, so it shows from any of them.
function tabBadges(c: Cluster, found: FleetHealth | undefined): Partial<Record<View, TabBadge>> {
  const badges: Partial<Record<View, TabBadge>> = {};
  if (found?.verdict === "unreachable") {
    badges.health = { shown: "!", state: "error", text: "Unreachable" };
  } else if (found !== undefined) {
    const count = found.problems ?? 0;
    if (count > 0) {
      const state = found.attention.some((a) => a.severity === "error") ? "error" : "warning";
      badges.health = { shown: String(count), state, text: `${count} to look at` };
    }
  }
  const failed = (c.machines ?? []).filter((m) => m.phase === "Failed").length;
  if (failed > 0) {
    badges.machines = { shown: String(failed), state: "error", text: `${failed} failed` };
  }
  return badges;
}

function ClusterViews({ cluster: c, view }: { cluster: Cluster; view: View }): JSX.Element {
  const badges = tabBadges(c, useFleet()?.health?.get(fleetKey(c)));
  return (
    <Views label={`${c.name}'s views`} open={view}>
      {views.map((v) => {
        const badge = badges[v.path];
        return (
          <Link
            key={v.path}
            to={clusterPath(c.namespace, c.name, v.path)}
            current={view === v.path}
            description={badge?.text}
          >
            {v.label}
            {badge && (
              <span className={`tab-badge tab-badge-${badge.state}`} aria-hidden="true">
                {badge.shown}
              </span>
            )}
          </Link>
        );
      })}
    </Views>
  );
}

const severityState: Record<Severity, "error" | "warning" | "progress"> = {
  error: "error",
  warning: "warning",
  progress: "progress",
};

// AttentionStrip carries the worst thing the cluster's health found onto its other views, with the
// way to the details, so nobody has to open Health to learn something is wrong. Health lists it all.
function AttentionStrip({ cluster: c, view }: { cluster: Cluster; view: View }): JSX.Element | null {
  const fleet = useFleet();
  const found = fleet?.health?.get(fleetKey(c));
  const underWay = fleet?.runs?.some(
    (r) => r.namespace === c.namespace && r.cluster === c.name && (r.state === "running" || r.state === "stalled"),
  );
  if (found === undefined || view === "health") {
    return null;
  }
  const health = clusterPath(c.namespace, c.name, "health");
  if (found.verdict === "unreachable") {
    return (
      <section className="attention-strip attention-strip-error" aria-label="Needs attention">
        <Status state="error" text="Unreachable" />
        {filled(found.workload) && <Detail>{found.workload}</Detail>}
        <Link to={health}>Health</Link>
      </section>
    );
  }
  // The run's own line tells its progress.
  const faults = faultsOf(
    underWay === true
      ? { ...found, attention: found.attention.filter((a) => a.severity !== "progress" || a.section === "addons") }
      : found,
  );
  if (faults === undefined) {
    return null;
  }
  const { worst: first, more } = faults;
  const fix = attentionFix(c, first);
  return (
    <section className={`attention-strip attention-strip-${first.severity}`} aria-label="Needs attention">
      <Status state={severityState[first.severity]} text={first.what} />
      {more > 0 || fix === undefined ? (
        <Link to={health}>{more > 0 ? `Health, ${more} more` : "Health"}</Link>
      ) : (
        (fix.view !== view || filled(first.machine)) && (
          <Link to={fix.to}>{fix.view === "machines" ? "Machine" : "Backups"}</Link>
        )
      )}
    </section>
  );
}

// autoUpgradeText reads the controller's record of the last automatic upgrade, "from to to at
// time", with the time in the reader's own terms.
function autoUpgradeText(upgraded: string): string {
  const { from, to, at } = /^(?<from>\S+) to (?<to>\S+) at (?<at>\S+)$/u.exec(upgraded)?.groups ?? {};
  if (at === undefined || Number.isNaN(Date.parse(at))) {
    return upgraded;
  }
  return `${from} to ${to}, ${dateTime(at)}`;
}

// buildText reads a template build's tag, build-YYYYMMDDhhmm in UTC, as a time in the reader's own
// terms.
export function buildText(build: string): string {
  const m = /^build-(?<y>\d{4})(?<mo>\d{2})(?<d>\d{2})(?<h>\d{2})(?<mi>\d{2})$/u.exec(build)?.groups;
  if (m === undefined) {
    return build;
  }
  const at = Date.UTC(Number(m["y"]), Number(m["mo"]) - 1, Number(m["d"]), Number(m["h"]), Number(m["mi"]));
  return `build ${dateTime(at)}`;
}

// nodeRefreshText reads the controller's record of the last node refresh, "from to to at time".
function nodeRefreshText(refreshed: string): string {
  const { from, to, at } = /^(?<from>\S+) to (?<to>\S+) at (?<at>\S+)$/u.exec(refreshed)?.groups ?? {};
  if (from === undefined || to === undefined || at === undefined || Number.isNaN(Date.parse(at))) {
    return refreshed;
  }
  return `${dateTime(at)}, from ${buildText(from)} to ${buildText(to)}`;
}

// NodeImageRows say which template builds a cluster's nodes are clones of, and when they move to a
// newer one.
function NodeImageRows({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const image = c.nodeImage;
  if (!image) {
    return null;
  }
  const paused = c.paused === true;
  const zone = upgradePolicy(c.variables["upgrades"]).window?.timeZone;
  let next = "None due";
  if (!image.refreshes) {
    next = "Off";
  } else if (paused) {
    next = "Not while paused";
  } else if (image.next?.build !== undefined) {
    next = `${scheduleTime(image.next.due, zone)}, to ${buildText(image.next.build)}`;
  } else if (image.next !== undefined) {
    next = `With the next build, from ${scheduleTime(image.next.due, zone)}`;
  }
  return (
    <>
      <dt>Node image</dt>
      <dd>
        {image.builds.length === 0
          ? "Unknown"
          : image.builds.map((b) => <div key={b.template}>{`${b.template}, ${buildText(b.build)}`}</div>)}
      </dd>
      <dt>Next node refresh</dt>
      <dd>
        {next}
        {image.skipped !== undefined && (
          <div className="muted">{`${buildText(image.skipped)} skipped: older kernel`}</div>
        )}
      </dd>
      {filled(image.last) && (
        <>
          <dt>Last node refresh</dt>
          <dd>{nodeRefreshText(image.last)}</dd>
        </>
      )}
    </>
  );
}

// whyNot says why a cluster's actions are off, for the disabled buttons to say.
function whyNot(c: Cluster, unread: boolean): string | undefined {
  if (unread) {
    return noConnection;
  }
  if (c.deleting) {
    return "Being deleted";
  }
  return c.allowed.change ? undefined : `Changes need VM.Allocate on pool ${poolName(c.pool)}`;
}

// pageNote is why the actions are off, beside them, naming what is in the way. A reason that holds one
// button alone stands with that button. A cluster being deleted says so in its status.
function pageNote(c: Cluster, unread: boolean): Block | undefined {
  if (c.deleting && !unread) {
    return undefined;
  }
  const why = whyNot(c, unread);
  if (why !== undefined) {
    return { why };
  }
  const action = headerActions.find(
    (a) => c.blocked?.[a] !== undefined && !((a === "upgrade" || a === "scale") && ownBlock(c, a) !== undefined),
  );
  if (action === undefined) {
    return c.paused === true
      ? { why: "Nothing upgrades, renews certificates or replaces machines while paused" }
      : undefined;
  }
  return c.blocked?.[action];
}

// Namespace names the cluster's namespace only where the fleet has more than one.
function Namespace({ name }: { name: string }): JSX.Element | null {
  const clusters = useFleet()?.clusters ?? [];
  return clusters.some((c) => c.namespace !== name) ? <span className="hint">{name}</span> : null;
}

// PageNote leaves out a reason that only names a run the page already shows.
function PageNote({ cluster: c, unread }: { cluster: Cluster; unread: boolean }): JSX.Element | null {
  const note = pageNote(c, unread);
  const told = useListedRun(note?.link);
  if (note === undefined || told) {
    return null;
  }
  return (
    <span className="page-note">
      <Reason block={note} />
    </span>
  );
}

// The page opens on the cluster as last read, or as the fleet list has it, while it reads it again.
// After a change the list reads it again too, so the rail does not lag behind the page.
function useListed(namespace: string, name: string): { listed: Cluster | undefined; relist: () => void } {
  const fleet = useFleet();
  return {
    listed: fleet?.clusters?.find((x) => x.namespace === namespace && x.name === name),
    relist: () => {
      void fleet?.reload();
    },
  };
}

function Marks({ cluster }: { cluster: MarkedCluster }): JSX.Element {
  return (
    <>
      {cluster.paused === true && <Status state="warning" text="Paused" />}{" "}
      {cluster.assistantsReadOnly === true && <Status state="idle" text="Read only for assistants" />}
    </>
  );
}

// DeletionNote says that an assistant's deletion of this cluster is counting down.
function DeletionNote({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const q = useFleet()?.requests?.find(
    (r) =>
      r.state === "delayed" &&
      r.action === "delete_cluster" &&
      r.clusters?.includes(`${c.namespace}/${c.name}`) === true,
  );
  if (q?.runsAt === undefined) {
    return null;
  }
  return (
    <p className="warning">
      <Countdown at={q.runsAt} words={delayedWords(q)[2]} />{" "}
      <Link to={`/approvals/${encodeURIComponent(q.id)}`}>{delayedWords(q)[1]}</Link>
    </p>
  );
}

export function ClusterDetail({
  namespace,
  name,
  view = "",
  headlamp,
  canCreate,
}: {
  namespace: string;
  name: string;
  view?: View;
  headlamp?: number | undefined;
  canCreate?: boolean | undefined;
}): JSX.Element {
  const { listed, relist } = useListed(namespace, name);
  const read = usePoll(
    () => api.cluster(namespace, name),
    (shown) => (shown && settled(shown) ? pollIdle : pollChanging),
    { cache: clusterCache, key: `${namespace}/${name}`, seed: listed },
  );
  const { data: c, error, errorStatus, reload } = read;
  const upgradeBlock = useNoUpgrade(c);
  useClusterChanges(() => {
    void reload();
  });
  const [action, setAction] = useState<Action>();
  const [downloadError, setDownloadError] = useState<string>();
  const [saved, setSaved] = useState<string>();
  const [resumeError, setResumeError] = useState<string>();
  useEffect(() => {
    void loadHealth();
  }, []);
  // Fetched rather than linked, so that a refusal shows here instead of as a broken download.
  const download = async (save: () => Promise<void>, done?: string): Promise<boolean> => {
    setDownloadError(undefined);
    setSaved(undefined);
    try {
      await save();
      setSaved(done);
      return true;
    } catch (err) {
      setDownloadError(errorMessage(err));
      return false;
    }
  };
  const [configAsk, setConfigAsk] = useState<"kubeconfig" | "talosconfig">();
  const [bundling, setBundling] = useState(false);
  const [bundleOutcome, setBundleOutcome] = useState<"saved" | "failed">();
  const saveBundle = async (asked: Cluster): Promise<void> => {
    setBundling(true);
    setBundleOutcome(undefined);
    try {
      const ok = await download(async () => {
        saveFile(await api.supportBundle(asked.namespace, asked.name), bundleName(asked.namespace, asked.name));
      });
      setBundleOutcome(ok ? "saved" : "failed");
    } finally {
      setBundling(false);
    }
  };
  const resumeFromPalette = async (asked: Cluster): Promise<void> => {
    try {
      await api.change(asked, { paused: false });
      void reload();
      relist();
    } catch (err) {
      setDownloadError(errorMessage(err));
    }
  };
  // Back up now and the etcd snapshot start where they are, and say so, so no view has to be open.
  const startFromPalette = async (asked: Cluster, intent: "backUp" | "etcdSnapshot"): Promise<void> => {
    try {
      await (intent === "backUp"
        ? api.backUp(asked.namespace, asked.name)
        : api.takeEtcdSnapshot(asked.namespace, asked.name));
      setSaved(intent === "backUp" ? "Backup started" : "Snapshot started");
    } catch (err) {
      setDownloadError(errorMessage(err));
    }
  };
  useIntent(c, { namespace, name }, (asked, intent) => {
    if (intent === "kubeconfig" || intent === "talosconfig") {
      setConfigAsk(intent);
    } else if (intent === "bundle") {
      void saveBundle(asked);
    } else if (intent === "ca") {
      void download(async () => saveCA(asked));
    } else if (intent === "resume") {
      void resumeFromPalette(asked);
    } else if (intent === "backUp" || intent === "etcdSnapshot") {
      void startFromPalette(asked, intent);
    } else if (intent === "restore") {
      navigate(`${clusterPath(asked.namespace, asked.name, "backups")}?restore=newest`, true);
    } else if (intent === "review") {
      navigate(`${clusterPath(asked.namespace, asked.name)}?review=1`, true);
    } else {
      setAction(intent);
    }
  });

  if (errorStatus === httpNotFound) {
    return (
      <section className="panel">
        <div className="toolbar">
          <h2>{name}</h2>
        </div>
        <p className="pad">
          Cluster not found. <Link to="/">All clusters</Link>
        </p>
      </section>
    );
  }
  if (!c) {
    return (
      <section className="panel">
        <ReadError read={read} />
        {!filled(error) && <Skeleton rows={6} />}
      </section>
    );
  }
  const unread = error !== undefined;
  const can = c.allowed.change && !c.deleting && !unread;
  const marked: MarkedCluster = c;
  const why = whyNot(c, unread);
  // The header's own view adds what the versions read says, so that Upgrade is off before it opens.
  const shown: Cluster = upgradeBlock === undefined ? c : { ...c, blocked: { ...c.blocked, upgrade: upgradeBlock } };
  const inHeadlamp = headlampOf(headlamp, c);
  const close = (): void => {
    setAction(undefined);
    void reload();
    relist();
  };

  return (
    <StagingProvider
      key={`${c.namespace}/${c.name}`}
      cluster={c}
      onApplied={() => {
        void reload();
      }}
    >
      <section className="page">
        <div className="page-head">
          <div className="page-title">
            <h2>
              <span className="id">{c.name}</span> <Namespace name={c.namespace} />{" "}
              <ClusterStatus cluster={c} unread={unread} /> <Marks cluster={marked} />
            </h2>
            <Facts cluster={c} />
            <DeletionNote cluster={c} />
            <PodsNote cluster={c} />
            {c.silenced !== undefined && (
              <SilenceLine
                namespace={c.namespace}
                name={c.name}
                silenced={c.silenced}
                can={can}
                why={why}
                onDone={close}
              />
            )}
          </div>
          <SilenceMenu
            namespace={c.namespace}
            name={c.name}
            silenced={c.silenced}
            changing={c.changing === true}
            can={can}
            why={why}
            onDone={close}
          />
          <ClusterActions
            note={<PageNote cluster={shown} unread={unread} />}
            cluster={shown}
            can={can}
            why={why}
            cloneable={canCreate !== false}
            headlamp={inHeadlamp}
            bundling={bundling}
            resume={<ResumeButton cluster={c} can={can} why={why} onResumed={close} onFailed={setResumeError} />}
            onAction={setAction}
            onConfig={setConfigAsk}
            onBundle={() => {
              void saveBundle(c);
            }}
            onCA={() => {
              void download(async () => saveCA(c));
            }}
          />
        </div>
        <Toast what={`Resume ${c.name} failed`} message={resumeError} onDismiss={() => setResumeError(undefined)} />
        <RunsProgress cluster={c} />
        <HeldUp cluster={c} />
        <AddonConflict cluster={c} />
        <ReadError read={read} />
        <Toast what="Download failed" message={downloadError} onDismiss={() => setDownloadError(undefined)} />
        {bundleOutcome !== undefined && (
          <output className="muted toast">{bundleOutcome === "saved" ? "Bundle saved" : "Bundle failed"}</output>
        )}
        <SavedNote text={saved} />
        {configAsk !== undefined && (
          <Dialog
            title={`Download ${configAsk}`}
            onClose={() => setConfigAsk(undefined)}
            onSubmit={() => {
              const kind = configAsk;
              setConfigAsk(undefined);
              void download(async () => saveConfig(c, kind), configSaved(kind));
            }}
            actions={
              <>
                <button type="button" onClick={() => setConfigAsk(undefined)}>
                  Cancel
                </button>
                <button type="submit" className="primary">
                  Download
                </button>
              </>
            }
          >
            <p>It gives full admin access to {c.name}. Keep the file private.</p>
          </Dialog>
        )}
        <Deleting
          cluster={c}
          onAbandoned={() => {
            void reload();
          }}
        />
        <RollStalled
          cluster={c}
          why={why}
          onRecovered={() => {
            void reload();
          }}
        />
        <QuorumLost
          cluster={c}
          why={why}
          onRecovered={() => {
            void reload();
          }}
        />

        <ClusterViews cluster={c} view={view} />
        <AttentionStrip cluster={c} view={view} />
        <DroppedNote />
        <div className="object">
          <div className="object-view">
            {view === "" && (
              <>
                <SummaryChecks cluster={c} />
                <AddonChangesWaiting
                  cluster={c}
                  can={can}
                  why={why}
                  onApplied={() => {
                    void reload();
                  }}
                />
                <Placement cluster={c} failed={error !== undefined} />
                <Summary
                  cluster={c}
                  can={can}
                  why={why}
                  onChanged={() => {
                    void reload();
                  }}
                />
              </>
            )}
            {view === "health" && (
              <Suspense fallback={<HealthSkeleton />}>
                <HealthView cluster={c} headlamp={inHeadlamp} />
              </Suspense>
            )}
            {view === "machines" && (
              <>
                <Pools cluster={c} can={can} why={why} />
                <Machines
                  cluster={c}
                  can={can}
                  why={why}
                  failed={error !== undefined}
                  onChanged={() => {
                    void reload();
                  }}
                />
              </>
            )}
            {view === "backups" && (
              <>
                <BackupsView cluster={c} can={can} onEdit={setAction} />
                <EtcdSnapshotsView cluster={c} can={can} onEdit={setAction} />
                <EtcdSizeView
                  cluster={c}
                  can={can}
                  onEdit={setAction}
                  onChanged={() => {
                    void reload();
                  }}
                />
              </>
            )}
            {view === "options" && <OptionsView cluster={c} can={can} onEdit={setAction} />}
            {view === "activity" && <ClusterActivity cluster={c} />}
          </div>
        </div>

        {/* The bar is the page's last child, so that it holds the foot of the column and the page ends above it. */}
        <StagedBar cluster={c} />
        {action !== undefined && <ActionDialog action={action} cluster={c} onClose={close} />}
      </section>
    </StagingProvider>
  );
}

// HeldUp is what holds a cluster up as the controller reports it on the Cluster, above every view:
// the error it last met there, and machines that are stuck.
function HeldUp({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  if (!filled(c.controllerError) && !filled(c.stalled)) {
    return null;
  }
  return (
    <>
      {filled(c.controllerError) && (
        <div className="error held-up" role="alert">
          <strong>Controller error</strong>
          <pre>{c.controllerError}</pre>
        </div>
      )}
      {filled(c.stalled) && (
        <div className="warning held-up">
          <strong>Machines stuck for 20 minutes</strong>
          <pre>{c.stalled}</pre>
        </div>
      )}
    </>
  );
}

const counted = (n: number, what: string): string => `${n} ${what}${n === 1 ? "" : "s"}`;

// Facts are what a cluster is, in a line under its name.
function Facts({ cluster: c }: { cluster: Cluster }): JSX.Element {
  return (
    <p className="facts">
      <span>{distributionName(c.distribution)}</span>
      <span className="id">
        {c.talos && "Kubernetes "}
        {shortVersion(c.running ?? c.version)}
        {c.running !== undefined && ` to ${shortVersion(c.version)}`}
      </span>
      {c.talos && <span className="id">Talos {c.talos.version}</span>}
      <span>
        {counted(c.controlPlane.desired, "control-plane node")}, {counted(c.workers.desired, "worker")}
      </span>
      {filled(c.endpoint) && <span className="id">{c.endpoint}</span>}
    </p>
  );
}

function ActionDialog({
  action,
  cluster: current,
  onClose,
}: {
  action: Action;
  cluster: Cluster;
  onClose: () => void;
}): JSX.Element {
  // A dialog starts from what is staged, so that a second change builds on the first.
  const c = useStaging()?.staged?.plan.cluster ?? current;
  if (action === "scale") {
    return (
      <ScaleDialog
        cluster={c}
        live={current}
        onClose={onClose}
        renderChecks={(after) => (
          <ScaleChecks cluster={c} after={after} healthPath={clusterPath(c.namespace, c.name, "health")} />
        )}
      />
    );
  }
  if (action === "upgrade") {
    return <UpgradeDialog cluster={c} live={current} onClose={onClose} />;
  }
  if (action === "pause") {
    return <PauseDialog cluster={c} onClose={onClose} />;
  }
  if (action === "delete") {
    return <DeleteDialog cluster={c} onClose={onClose} />;
  }
  if (action === "backups") {
    return <BackupsDialog cluster={c} onClose={onClose} />;
  }
  if (action === "etcdSnapshots") {
    return <EtcdSnapshotsDialog cluster={c} onClose={onClose} />;
  }
  if (action === "autoscaler") {
    return <AutoscalerDialog cluster={c} onClose={onClose} />;
  }
  if (action === "addPool") {
    return <AddPoolDialog cluster={c} onClose={onClose} />;
  }
  return <OptionDialog action={action} cluster={c} onClose={onClose} />;
}

// ExtraForm is the form of an on or off setting whose dialog lives with a view of its own.
function ExtraForm({
  cluster: c,
  action,
  onClose,
}: {
  cluster: Cluster;
  action: OptionAction | "backups" | "etcdSnapshots" | "autoscaler";
  onClose: () => void;
}): JSX.Element {
  if (action === "backups") {
    return <BackupsDialog cluster={c} onClose={onClose} />;
  }
  if (action === "etcdSnapshots") {
    return <EtcdSnapshotsDialog cluster={c} onClose={onClose} />;
  }
  if (action === "autoscaler") {
    // The autoscaler's row has its own button and no form.
    return <span hidden />;
  }
  return <OptionDialog action={action} cluster={c} onClose={onClose} />;
}

// OptionsView is the Options view, with the rows of the settings whose dialogs live with views of
// their own, and the autoscaler's, which lives with the Scale dialog's.
function OptionsView({
  cluster: c,
  can,
  onEdit,
}: {
  cluster: Cluster;
  can: boolean;
  onEdit: (a: Action) => void;
}): JSX.Element {
  // Rows stay listed while the class's targets are not known, so a failed read hides none.
  const { targets, read: classesRead } = useClassTargets(c.class);
  const offered = targets === undefined || targets.length > 0;
  const staged = useStaging()?.staged?.plan.cluster;
  const { inEffect } = siteZone(classesRead.data ?? []);
  const more = (shown: Cluster): OptionRow<"backups" | "etcdSnapshots" | "autoscaler">[] => [
    ...backupsRows(shown, offered, inEffect),
    ...etcdSnapshotsRows(shown, offered, inEffect),
    {
      label: "Autoscaler",
      value: autoscalerText(shown),
      group: "Nodes",
      action: "autoscaler",
      name: "the autoscaler",
    },
  ];
  return (
    <ReadSection read={classesRead}>
      {() => <Options cluster={c} staged={staged} can={can} onEdit={onEdit} more={more} Form={ExtraForm} />}
    </ReadSection>
  );
}

interface Check {
  label: string;
  view: View;
  /** Absent for a figure, which is no state. */
  state?: "ok" | "warning" | "progress";
  value: string;
}

function readyCheck(label: string, { ready, desired }: Cluster["workers"], machines: Machine[]): Check {
  const short = onlyChanging(machines) && machines.some((m) => !m.ready) ? "progress" : "warning";
  return { label, view: "machines", state: ready < desired ? short : "ok", value: `${ready} of ${desired} ready` };
}

// certificateCheck is undefined while the fleet's health does not tell.
function certificateCheck(health: FleetHealth | undefined): Check | undefined {
  if (health === undefined || health.verdict === "unreachable") {
    return undefined;
  }
  const check = { label: "Certificates", view: "health" } as const;
  if (health.attention.some((a) => a.what === "Certificates expire")) {
    return { ...check, state: "warning", value: "Expire soon" };
  }
  if (health.attention.some((a) => a.what === "Renewing certificates")) {
    return { ...check, state: "progress", value: "Renewing" };
  }
  return (health.more ?? 0) > 0 ? undefined : { ...check, state: "ok", value: "None expire in 60 days" };
}

function backupCheck(read: ClusterBackups | undefined): Check | undefined {
  if (read === undefined || !read.reachable) {
    return undefined;
  }
  const check = { label: "Last backup", view: "backups" } as const;
  return read.lastBackup === undefined
    ? { ...check, state: "warning", value: "None yet" }
    : { ...check, state: read.attention.length > 0 ? "warning" : "ok", value: `${age(read.lastBackup)} ago` };
}

// SummaryChecks leads the summary with how the cluster stands.
function SummaryChecks({ cluster: c }: { cluster: Cluster }): JSX.Element {
  const health = useFleet()?.health?.get(fleetKey(c));
  const { enabled } = backupsOf(c.variables["backups"]);
  const backups = usePoll(async () => (enabled ? api.backups(c.namespace, c.name) : undefined), pollIdle);
  const machines = (role: Machine["role"]): Machine[] => (c.machines ?? []).filter((m) => m.role === role);
  const checks = [
    readyCheck("Control plane", c.controlPlane, machines("control-plane")),
    readyCheck("Workers", c.workers, machines("worker")),
    { label: "CPU", view: "machines" as const, value: cpuText(c.usage) },
    { label: "Memory", view: "machines" as const, value: memoryText(c.usage) },
    backupCheck(backups.data),
    certificateCheck(health),
  ].filter((x) => x !== undefined);
  return (
    <div className="box">
      <ul className="glance summary-checks" aria-label="At a glance">
        {checks.map((x) => (
          <li key={x.label}>
            <Link className="glance-item" to={clusterPath(c.namespace, c.name, x.view)}>
              <span className="muted">{x.label}</span>
              {x.state === undefined ? <span>{x.value}</span> : <Status state={x.state} text={x.value} />}
            </Link>
          </li>
        ))}
      </ul>
    </div>
  );
}

function Summary({
  cluster: c,
  can,
  why,
  onChanged,
}: {
  cluster: Cluster;
  can: boolean;
  why: string | undefined;
  onChanged: () => void;
}): JSX.Element {
  // The header already says the status, distribution, versions, node counts and endpoint.
  return (
    <div className="box">
      <dl className="summary summary-columns">
        {!backsUp(c) && (
          <>
            <dt>Backups</dt>
            <dd className="muted">No backups</dd>
          </>
        )}
        {c.nodeOS && (
          <>
            <dt>Node OS</dt>
            <dd>{c.nodeOS.title}</dd>
          </>
        )}
        {!filled(c.endpoint) && (
          <>
            <dt>API endpoint</dt>
            <dd>Not assigned yet</dd>
          </>
        )}
        <dt>Pod range</dt>
        <dd>{(c.pods ?? []).join(", ") || "Default"}</dd>
        <dt>Service range</dt>
        <dd>{(c.services ?? []).join(", ") || "Default"}</dd>
        {(c.webInterfaces?.length ?? 0) > 0 && (
          <>
            <dt>Web interfaces</dt>
            <dd>
              {c.webInterfaces?.map((w) => (
                <div key={w.name}>
                  <a href={w.url} target="_blank" rel="noopener noreferrer">
                    {w.name}
                  </a>{" "}
                  <span className="muted">{new URL(w.url).host}</span>
                </div>
              ))}
            </dd>
          </>
        )}
        <dt>Assistants</dt>
        <dd>
          <ReadOnlyMark cluster={c} can={can} onChanged={onChanged} />
        </dd>
        {c.talos && <TalosRows talos={c.talos} />}
        {c.workerPools.some((p) => p.autoscaling) && (
          <>
            <dt>Worker pools</dt>
            <dd>
              {c.workerPools.map((p) => (
                <div key={p.name}>{`${poolLabel(p.name, c.workerPools)}: ${poolText(p)}`}</div>
              ))}
            </dd>
          </>
        )}
        <dt>Proxmox VE pool</dt>
        <dd>{poolName(c.pool)}</dd>
        <dt>Namespace</dt>
        <dd>{c.namespace}</dd>
        <dt>Created</dt>
        <dd>
          {dateTime(c.created)}
          {filled(c.createdBy) && ` by ${c.createdBy}`}
        </dd>
        {filled(c.autoUpgraded) && (
          <>
            <dt>Last automatic upgrade</dt>
            <dd>{autoUpgradeText(c.autoUpgraded)}</dd>
          </>
        )}
        <NodeImageRows cluster={c} />
      </dl>
      {filled(c.talos?.failed) && (
        <TalosFailure cluster={c} failed={c.talos.failed} can={can} why={why} onRetried={onChanged} />
      )}
      <RecoveryState cluster={c} />
    </div>
  );
}

// preferredTarget is the newest version the cluster may move to, by minor, patch and build, or the
// one it runs without any.
function preferredTarget(targets: string[], held: string[], running: string): string {
  const open = targets.filter((v) => !held.includes(v));
  const sorted = open.toSorted((a, b) => {
    const [x, y] = [versionKey(a), versionKey(b)];
    return (y[0] ?? 0) - (x[0] ?? 0) || (y[1] ?? 0) - (x[1] ?? 0) || (y[2] ?? 0) - (x[2] ?? 0);
  });
  return sorted[0] ?? running;
}

// offeredOf is what the versions read offers. A failed read leaves the version to be typed in, as
// when the server has none to offer. Pending, nothing is offered yet.
function offeredOf(read: { data: Versions | undefined; error: string | undefined }): Versions | undefined {
  if (read.data !== undefined || read.error === undefined) {
    return read.data;
  }
  return { versions: [] };
}

// useNoUpgrade is noUpgrade with the versions read for it.
function useNoUpgrade(c: Cluster | undefined): Block | undefined {
  const asked = c === undefined ? undefined : versionsAsked(c);
  const read = usePoll(
    async () => (asked === undefined ? undefined : api.versions(asked.distribution, asked.os)),
    pollIdle,
  );
  const { reload } = read;
  // A page that opens before the cluster is read reads the versions once it is.
  const key = asked === undefined ? undefined : `${asked.distribution}/${asked.os ?? ""}`;
  useEffect(() => {
    if (key !== undefined) {
      void reload();
    }
  }, [key, reload]);
  return c === undefined || read.error !== undefined ? undefined : noUpgrade(c, read.data);
}

// versionState names the version the plan holds: planned apart from the one running, else as it goes.
function versionState(c: Cluster, planned: boolean): string {
  if (planned) {
    return "planned";
  }
  return c.running === undefined ? "running" : "upgrading";
}

function UpgradeDialog({
  cluster: c,
  live,
  onClose,
}: {
  cluster: Cluster;
  /** The cluster as it runs, where `cluster` is as the plan has it. */
  live: Cluster;
  onClose: () => void;
}): JSX.Element {
  // Until one is chosen, the newest the cluster may move to.
  const [chosen, setChosen] = useState<string>();
  const { busy, error, send } = useChange(c, onClose);
  // A kubeadm cluster moves only to versions with a template on its node OS.
  const kubeadmOS = c.distribution === "kubeadm" && c.nodeOS ? nodeOSKey(c.nodeOS) : undefined;
  const versionsRead = usePoll(async () => api.versions(c.distribution, kubeadmOS), pollIdle);
  const offered = offeredOf(versionsRead);
  const targets = upgradeTargets(c.version, [...(offered?.versions ?? []), ...(offered?.older ?? [])]);
  const talos = useTalosReleases(c.talos !== undefined);
  const running = c.talos?.version ?? "";
  const held = c.talos ? targets.filter((v) => !runsKubernetes(talos, running, v)) : [];
  const version = chosen ?? preferredTarget(targets, held, c.version);
  const read = usePlan(c, version);
  const going = rollingOut(c);
  const changing = version !== c.version && !going;
  // The plan may already hold a version the cluster does not run yet.
  const planned = live.version !== c.version;
  const checks = useChecks({ before: c, version, read, change: true, on: changing });
  return (
    <Dialog
      title={`Upgrade ${c.name}`}
      onClose={onClose}
      onSubmit={() => {
        void send({ version });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changing} problem={read?.error !== undefined}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <Field
        label="Kubernetes version"
        hint={`One minor version at a time, now ${shortVersion(c.running ?? c.version)}`}
      >
        {(id) => {
          if (offered === undefined) {
            return (
              <p id={id} className="muted">
                Loading…
              </p>
            );
          }
          return (
            <select id={id} value={version} disabled={going} onChange={(e) => setChosen(e.target.value)}>
              {planned && (
                <option value={live.version} disabled>
                  {live.version} (running)
                </option>
              )}
              <option value={c.version} disabled>
                {c.version} ({versionState(c, planned)})
              </option>
              {targets.map((v) => (
                <option key={v} value={v} disabled={held.includes(v)}>
                  {held.includes(v) ? `${v} (needs newer Talos)` : v}
                </option>
              ))}
            </select>
          );
        }}
      </Field>
      <ReadError read={versionsRead} />
      <NoTarget
        c={c}
        error={versionsRead.data?.error}
        empty={versionsRead.data !== undefined && targets.length === 0}
        going={going}
        planned={planned}
      />
      {c.talos && <TalosNote running={running} held={held} upgrading={filled(c.talos.upgrading)} />}
      {changing && (
        <ChecksList checks={checks} healthPath={clusterPath(c.namespace, c.name, "health")} label="Before upgrading" />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

// ResumeButton has Cluster API reconcile a paused cluster again at once: it changes nothing a plan
// could review, and what a paused cluster waits for, such as expiring certificates, should not wait.
function ResumeButton({
  cluster: c,
  can,
  why,
  onResumed,
  onFailed,
}: {
  cluster: Cluster;
  can: boolean;
  why: string | undefined;
  onResumed: () => void;
  onFailed: (message: string | undefined) => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const planned = useStaging()?.staged !== undefined;
  const resume = async (): Promise<void> => {
    setBusy(true);
    onFailed(undefined);
    try {
      await api.change(c, { paused: false });
      onResumed();
    } catch (err) {
      onFailed(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <GateButton
      type="button"
      className={planned ? "" : "primary"}
      disabled={!can || busy}
      title={why}
      reason={reasonOf(c.blocked, "resume")}
      onClick={() => {
        void resume();
      }}
    >
      Resume
    </GateButton>
  );
}

// One rule for what acts at once: what disrupts asks first, what restores or only holds back
// new work does not. Pausing stops upgrades and repairs, so it asks. Resuming, and cordoning a node
// (running pods stay), act at once.
// PauseDialog asks before pausing, which acts at once and is not staged.
function PauseDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const pause = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.change(c, { paused: true });
      onClose();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Pause cluster ${c.name}`}
      onClose={onClose}
      onSubmit={() => {
        void pause();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy}>
            Pause cluster
          </button>
        </>
      }
    >
      <p>Acts at once. Nothing upgrades, renews certificates or replaces machines until you resume.</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}

// NoTarget says why the upgrade dialog has no version to offer.
function NoTarget({
  c,
  error,
  empty,
  going,
  planned,
}: {
  c: Cluster;
  error: string | undefined;
  empty: boolean;
  going: boolean;
  planned: boolean;
}): JSX.Element | null {
  if (going) {
    return <p className="muted">An upgrade is running.</p>;
  }
  if (!empty) {
    return null;
  }
  if (error !== undefined) {
    return <p className="muted">{error}</p>;
  }
  if (planned) {
    return <p className="muted">Nothing newer than the plan.</p>;
  }
  return (
    <p className="muted">
      {c.distribution === "kubeadm" ? (
        <>
          No newer VM template. Build one under <Link to={templatesPath}>Templates</Link>.
        </>
      ) : (
        "No newer version"
      )}
    </p>
  );
}

// TalosNote says what the Talos release in the way holds back: versions it does not run, or the
// whole upgrade while Talos itself upgrades.
function TalosNote({
  running,
  held,
  upgrading,
}: {
  running: string;
  held: string[];
  upgrading: boolean;
}): JSX.Element | null {
  const notes = [
    ...(held.length > 0
      ? [`Talos ${running} does not run ${held.join(" or ")}: upgrade Talos first, under Options.`]
      : []),
    ...(upgrading ? ["Waits for the Talos upgrade."] : []),
  ];
  return notes.length > 0 ? <p className="muted">{notes.join(" ")}</p> : null;
}

function DeleteDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const fleet = useFleet();
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [dropSnapshots, setDropSnapshots] = useState(false);
  const etcd = etcdSnapshotsOf(c.variables["etcdSnapshots"]);
  const onVolume = etcd.enabled && etcd.target === undefined;
  // A new cluster of the same name and target restores what stays behind.
  const kept = [
    ...(backupsOf(c.variables["backups"]).enabled ? ["Backups"] : []),
    ...(etcd.enabled && !onVolume ? ["etcd snapshots"] : []),
  ];
  const remove = async (): Promise<void> => {
    setBusy(true);
    try {
      await api.remove(c.namespace, c.name, { confirm: typed.trim(), deleteEtcdSnapshots: dropSnapshots });
      fleet?.show({ ...c, deleting: true });
      navigate("/");
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Delete cluster ${c.name}`}
      onClose={onClose}
      onSubmit={() => {
        void remove();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy || typed.trim() !== c.name}>
            Delete cluster
          </button>
        </>
      }
    >
      <p>{clusterDeleted(c)}</p>
      {kept.length > 0 && <p>{`${kept.join(" and ")} stay in the target.`}</p>}
      {onVolume && (
        <label className="check">
          <input type="checkbox" checked={dropSnapshots} onChange={(e) => setDropSnapshots(e.target.checked)} /> Delete
          etcd snapshots
        </label>
      )}
      <Field label="Confirm name" hint={`Type ${c.name}.`}>
        {(id) => <input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" />}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}
