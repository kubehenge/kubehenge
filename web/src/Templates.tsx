import { useEffect, useState, type JSX } from "react";

import { api } from "./api";
import { anyBlocked, Reason, blockOf, GateButton } from "./blocked";
import { undone } from "./consequences";
import { useNotAnswering } from "./fleet";
import { choosable, cpuNote, defaultNodeOS, findNodeOS, forDistribution, nodeOSKey, nodeOSLabel } from "./node-os";
import { offlineOf, silentNodes, unreachable } from "./offline-nodes";
import { ReleasePins } from "./ReleasePins";
import { loadingReleases, offeredReleases, releaseToMake, talosExample, talosRelease, useTalosReleases } from "./Talos";
import { ScheduleEdit } from "./TemplateSchedule";
import type {
  Block,
  DownTemplate,
  Job,
  NodeOS,
  PveNode,
  SetupStatus,
  Storage,
  TalosReleases,
  TemplateHardware,
  TemplateRefresh,
  TemplateRequest,
  Templates as TemplatesRead,
  VMTemplate,
} from "./types";
import {
  dateTime,
  Choice,
  Detail,
  Dialog,
  ErrorBox,
  Field,
  Info,
  Status,
  distributionName,
  errorMessage,
  filled,
  logLines,
  pollIdle,
  pollRunning,
  sentence,
  sole,
  usePoll,
  weekdayName,
  ReadError,
} from "./ui";
import { oneOf } from "./values";

const kubernetesVersion = /^v1\.\d+\.\d+$/u;

const unreadTemplates = "Templates not read.";

export function Templates({ status, onStarted }: { status: SetupStatus; onStarted: () => void }): JSX.Element {
  return (
    <>
      <TemplatesBox status={status} onStarted={onStarted} />
      <ReleasePins />
    </>
  );
}

const templatesPace = (d: TemplatesRead | undefined): number =>
  d?.job?.state === "running" || refreshBusy(d?.refresh) || anyBlocked(d?.blocked) ? pollRunning : pollIdle;

const buildBlock = (d: TemplatesRead | undefined): Block | undefined => blockOf(d?.blocked, "template");
const buildReason = (d: TemplatesRead | undefined, down: string | undefined): string | undefined =>
  buildBlock(d)?.why ?? down;

function LeftOutTemplates({
  down,
  unread,
}: {
  down: DownTemplate[] | undefined;
  unread: DownTemplate[] | undefined;
}): JSX.Element {
  return (
    <>
      {down?.map((d) => (
        <p className="warning" key={d.vmid}>
          Template {d.name ?? `VM ${d.vmid}`} is on node {d.node}, which is down.
        </p>
      ))}
      {unread?.map((d) => (
        <p className="warning" key={d.vmid}>
          Template {d.name ?? `VM ${d.vmid}`} on node {d.node} is unread.
        </p>
      ))}
    </>
  );
}

function TemplatesBox({ status, onStarted }: { status: SetupStatus; onStarted: () => void }): JSX.Element {
  const read = usePoll(api.templates, templatesPace);
  const { data, reload } = read;
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState<VMTemplate>();
  const [rolling, setRolling] = useState<VMTemplate>();
  const job = data?.job;
  const building = job?.state === "running";
  const block = buildBlock(data);
  const down = useNotAnswering();
  const why = buildReason(data, down);

  return (
    <div className="box">
      <div className="section-head">
        <h3>VM templates</h3>
        <GateButton
          type="button"
          className="primary"
          disabled={!data || building}
          title={!data && filled(read.error) ? unreadTemplates : undefined}
          reason={why}
          onClick={() => setCreating(true)}
        >
          Build template
        </GateButton>
        <Reason block={block} />
      </div>
      <ReadError read={read} />
      <LeftOutTemplates down={data?.down} unread={data?.unread} />
      {data && data.templates.length === 0 && <p>No templates yet</p>}
      {data && data.templates.length > 0 && (
        <TemplateTable templates={data.templates} building={building} onRollout={setRolling} onDelete={setDeleting} />
      )}
      {job && <BuildJob job={job} />}
      {!data && filled(read.error) && <p className="muted">{unreadTemplates}</p>}
      {data && (
        <AutomaticBuilds
          status={status}
          onStarted={onStarted}
          refresh={data.refresh}
          why={why}
          onAsked={() => {
            void reload();
          }}
        />
      )}
      {creating && (
        <BuildDialog
          nodeOSes={data?.nodeOSes ?? []}
          onClose={() => setCreating(false)}
          onStarted={() => {
            setCreating(false);
            void reload();
          }}
        />
      )}
      <RolloutDialog
        template={rolling}
        onClose={() => setRolling(undefined)}
        onDone={() => {
          setRolling(undefined);
          void reload();
        }}
      />
      {deleting && (
        <DeleteDialog
          template={deleting}
          onClose={() => setDeleting(undefined)}
          onDeleted={() => {
            setDeleting(undefined);
            void reload();
          }}
        />
      )}
    </div>
  );
}

function templateState(t: VMTemplate): { state: "ok" | "warning" | "idle"; text: string } {
  if (t.unused === true) {
    return { state: "warning", text: "Old build, not used" };
  }
  if (t.older === true) {
    return { state: "warning", text: "Skipped, older kernel" };
  }
  if (t.newest === true && (t.rollout?.clusters.length ?? 0) > 0) {
    return { state: "ok", text: "Next to roll out" };
  }
  return filled(t.inUse) ? { state: "ok", text: "In use" } : { state: "idle", text: "Not used" };
}

function TemplateStatus({ t }: { t: VMTemplate }): JSX.Element {
  const { state, text } = templateState(t);
  return <Status state={state} text={text} />;
}

function lineTitle(line: string, [first]: VMTemplate[]): string {
  const distribution = /^kubehenge-(?<distribution>rke2|k3s|kubeadm|talos)\b/u.exec(line)?.groups?.["distribution"];
  if (distribution === undefined || first?.unused === true) {
    return line;
  }
  const version = /v\d+\.\d+(?:\.\d+)?/u.exec(line)?.[0];
  const name = distribution === "talos" ? "Talos Linux" : distributionName(distribution);
  return [name, version, first?.nodeOS].filter(Boolean).join(", ");
}

function TemplateTable({
  templates,
  building,
  onRollout,
  onDelete,
}: {
  templates: VMTemplate[];
  building: boolean;
  onRollout: (t: VMTemplate) => void;
  onDelete: (t: VMTemplate) => void;
}): JSX.Element {
  const down = useNotAnswering();
  const lines = templates.reduce(
    (m, t) => m.set(t.line, [...(m.get(t.line) ?? []), t]),
    new Map<string, VMTemplate[]>(),
  );
  const kinds = new Set(templates.map((t) => JSON.stringify(t.hardware ?? null)));
  const same = kinds.size === 1 ? templates[0]?.hardware : undefined;
  return (
    <>
      {same !== undefined && (
        <dl className="summary hardware">
          <dt>Hardware</dt>
          <dd>{hardwareText(same)}</dd>
        </dl>
      )}
      <div className="scroll">
        <table className="grid stack-wide templates">
          <thead>
            <tr>
              <th>Build</th>
              <th>VM</th>
              <th>State</th>
              <th>Used by</th>
              <th>
                <span className="visually-hidden">Actions</span>
              </th>
            </tr>
          </thead>
          {[...lines].map(([line, builds]) => (
            <tbody key={line}>
              <tr className="group-row">
                <th colSpan={5} scope="colgroup">
                  <h3>{lineTitle(line, builds)}</h3>
                </th>
              </tr>
              {builds.map((t) => (
                <tr key={t.vmid}>
                  <td data-label="Build">
                    <BuildCell t={t} />
                    {same === undefined && <div className="muted">{hardwareText(t.hardware)}</div>}
                  </td>
                  <td data-label="VM">
                    <span className="mono">{t.vmid}</span> <span className="muted">on {t.node}</span>
                  </td>
                  <td data-label="State">
                    <TemplateStatus t={t} />
                  </td>
                  <td data-label="Used by">{t.inUse ?? "None"}</td>
                  <td className="row-action">
                    {t.rollout !== undefined && t.rollout.why !== "Nothing to move" ? (
                      <>
                        <GateButton
                          ariaLabel={`Roll out ${t.name}`}
                          reason={filled(t.rollout.why) ? t.rollout.why : down}
                          onClick={() => onRollout(t)}
                        >
                          Roll out
                        </GateButton>
                        {filled(t.rollout.why) && <div className="muted">{t.rollout.why}</div>}
                      </>
                    ) : (
                      !filled(t.inUse) && (
                        <GateButton disabled={building} ariaLabel={`Delete ${t.name}`} onClick={() => onDelete(t)}>
                          Delete
                        </GateButton>
                      )
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          ))}
        </table>
      </div>
    </>
  );
}

export function hardwareText(h: TemplateHardware | undefined): JSX.Element | string {
  if (h === undefined) {
    return <span className="muted">Not recorded</span>;
  }
  const options = [h.ssd && "SSD", h.discard && "discard", h.ioThread && "IO thread", h.numa && "NUMA"].filter(
    (o): o is string => typeof o === "string",
  );
  return [h.cpuType, ...options].join(", ");
}

function BuildJob({ job }: { job: Job }): JSX.Element {
  const log = job.log ?? [];
  return (
    <div aria-live="polite">
      <div className={job.state === "failed" ? "error" : "muted"}>
        {job.state === "running" && `Building, started by ${job.user}…`}
        {job.state === "succeeded" && `Built by ${job.user}. New clusters can use it within 30 s`}
        {job.state === "failed" && `Build by ${job.user} failed`}
        {job.state === "failed" && filled(job.error) && <Detail>{job.error}</Detail>}
      </div>
      {log.length > 0 && (
        <details open={job.state === "running"}>
          <summary>Log</summary>
          <pre className="log" aria-label="Template log">
            {log.slice(-logLines).join("\n")}
          </pre>
        </details>
      )}
    </div>
  );
}

export function refreshBusy(r: TemplateRefresh | undefined): boolean {
  return r !== undefined && (r.last?.state === "running" || r.requested.length > 0);
}

function lastRun(last: NonNullable<TemplateRefresh["last"]>): string {
  const by = filled(last.trigger) && last.trigger !== "schedule" ? ` (${last.trigger})` : "";
  const when = last.finished ?? last.started;
  const at = when === undefined ? "" : `, ${dateTime(when)}`;
  if (last.state === "running") {
    return `Building ${last.lines.length > 0 ? last.lines.join(", ") : "the templates"}${by}…`;
  }
  return `${last.state}${by}${at}`;
}

function AutomaticBuilds({
  status,
  onStarted,
  refresh,
  why,
  onAsked,
}: {
  status: SetupStatus;
  onStarted: () => void;
  refresh?: TemplateRefresh | undefined;
  why: string | undefined;
  onAsked: () => void;
}): JSX.Element {
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState(false);
  if (refresh === undefined) {
    return (
      <section aria-label="Automatic builds">
        <h4>Automatic builds</h4>
        <ScheduleEdit status={status} onStarted={onStarted}>
          <span className="muted">Off</span>
        </ScheduleEdit>
      </section>
    );
  }
  const asked = refresh.requested.includes("refresh");
  const running = refresh.last?.state === "running";
  const buildNow = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.refreshTemplates();
      setAsking(false);
      onAsked();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section aria-label="Automatic builds">
      <h4>
        Automatic builds{" "}
        <Info about="automatic builds">Rebuilds every node OS template weekly. Build now does that at once.</Info>
      </h4>
      <dl className="summary">
        <dt>Schedule</dt>
        <dd>
          <ScheduleEdit status={status} refresh={refresh} onStarted={onStarted}>
            Every {weekdayName(refresh.weekday)}, {refresh.time} {refresh.timeZone}
          </ScheduleEdit>
        </dd>
        {refresh.next !== undefined && (
          <>
            <dt>Next build</dt>
            <dd>
              {dateTime(refresh.next, refresh.timeZone)} {refresh.timeZone}
            </dd>
          </>
        )}
        <dt>Rollout</dt>
        <dd>
          After {refresh.soakHours} h, in each cluster's upgrade window{" "}
          <Info about="rollout">
            A build reaches a cluster after {refresh.soakHours} h, in its upgrade window. One with an older kernel than
            the previous build is skipped.
          </Info>
        </dd>
        <dt>Kept</dt>
        <dd>2 newest builds, and any in use</dd>
        {refresh.last && (
          <>
            <dt>Last run</dt>
            <dd aria-live="polite" className={refresh.last.state === "failed" ? "error" : "muted"}>
              {lastRun(refresh.last)}
              {refresh.last.state === "failed" && filled(refresh.last.error) && <Detail>{refresh.last.error}</Detail>}
            </dd>
          </>
        )}
      </dl>
      <div aria-live="polite">
        {asked && !running && <p className="muted">Starting within a minute</p>}
        {refresh.last && refresh.last.log.length > 0 && (
          <details open={running}>
            <summary>Log</summary>
            <pre className="log" aria-label="Automatic build log">
              {refresh.last.log.slice(-logLines).join("\n")}
            </pre>
          </details>
        )}
      </div>
      <ErrorBox message={error} />
      <div className="actions">
        <GateButton type="button" disabled={busy || asked || running} reason={why} onClick={() => setAsking(true)}>
          Build now
        </GateButton>
      </div>
      {asking && (
        <Dialog
          title="Build now"
          onClose={() => setAsking(false)}
          onSubmit={() => {
            void buildNow();
          }}
          actions={
            <>
              <button type="button" onClick={() => setAsking(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={busy}>
                Build now
              </button>
            </>
          }
        >
          <p>
            Rebuilds every node OS template with its updates, as the weekly build does. It occupies a Proxmox VE node.
          </p>
          <ErrorBox message={error} />
        </Dialog>
      )}
    </section>
  );
}

const distributions = ["rke2", "k3s", "kubeadm", "talos"] as const;

function talosHint(releases: TalosReleases | undefined): string | undefined {
  const reason = releases?.error;
  return filled(reason) ? `${sentence(reason)} Such as ${talosExample}` : undefined;
}

function releaseLabel(r: TalosReleases, v: string): string {
  const notes = [...(v === r.default ? ["default"] : []), ...(r.templates.includes(v) ? ["has a template"] : [])];
  return notes.length > 0 ? `${v} (${notes.join(", ")})` : v;
}

interface BuildForm {
  distribution: (typeof distributions)[number];
  nodeOS: string;
  kubernetesVersion: string;
  talosVersion: string;
  node: string;
  storage: string;
  importStorage: string;
  isoStorage: string;
  cpuType: string;
  ssd: HardwareChoice;
  discard: HardwareChoice;
  ioThread: HardwareChoice;
  numa: HardwareChoice;
}

type HardwareChoice = "" | "on" | "off";

const hardwareOptions = [
  { key: "ssd", label: "SSD" },
  { key: "discard", label: "Discard" },
  { key: "ioThread", label: "IO thread" },
  { key: "numa", label: "NUMA" },
] as const;

const cpuTypePattern = /^[\w.-]+$/u;

const cpuTypes = ["host", "max", "kvm64", "x86-64-v2-AES", "x86-64-v3", "x86-64-v4"];

export function buildRequest(f: BuildForm): TemplateRequest {
  const req: TemplateRequest = {
    distribution: f.distribution,
    node: f.node,
    storage: f.storage,
    importStorage: f.importStorage,
  };
  if (f.cpuType.trim()) {
    req.cpuType = f.cpuType.trim();
  }
  for (const { key } of hardwareOptions) {
    if (f[key]) {
      req[key] = f[key] === "on";
    }
  }
  if (f.distribution === "kubeadm") {
    req.kubernetesVersion = f.kubernetesVersion.trim();
  }
  if (f.distribution === "talos") {
    req.talosVersion = f.talosVersion.trim();
  } else if (f.nodeOS) {
    req.nodeOS = f.nodeOS;
  }
  if (f.isoStorage) {
    req.isoStorage = f.isoStorage;
  }
  return req;
}

export function buildProblems(f: BuildForm): Partial<Record<keyof BuildForm, string>> {
  const p: Partial<Record<keyof BuildForm, string>> = {};
  if (f.distribution === "kubeadm" && !kubernetesVersion.test(f.kubernetesVersion.trim())) {
    p.kubernetesVersion = "Enter a version such as v1.36.5";
  }
  if (f.distribution === "talos" && !talosRelease.test(f.talosVersion.trim())) {
    p.talosVersion = `Enter a release such as ${talosExample}`;
  }
  if (!f.node) {
    p.node = "Choose a Proxmox VE node";
  }
  if (!f.storage) {
    p.storage = "Choose a storage";
  }
  if (!f.importStorage) {
    p.importStorage = "Choose a storage";
  }
  if (f.cpuType.trim() && !cpuTypePattern.test(f.cpuType.trim())) {
    p.cpuType = "Enter a CPU type such as host or x86-64-v3";
  }
  return p;
}

function NodeOSField({
  nodeOSes,
  value,
  onChange,
}: {
  nodeOSes: NodeOS[];
  value: string;
  onChange: (v: string) => void;
}): JSX.Element | null {
  if (nodeOSes.length === 0) {
    return null;
  }
  return (
    <Field label="Node OS" hint={cpuNote(findNodeOS(nodeOSes, value), nodeOSes)}>
      {(id) => (
        <select id={id} value={value} onChange={(e) => onChange(e.target.value)}>
          {nodeOSes.map((o) => (
            <option key={nodeOSKey(o)} value={nodeOSKey(o)} disabled={!choosable(o)}>
              {nodeOSLabel(o)}
            </option>
          ))}
        </select>
      )}
    </Field>
  );
}

const other = "__other__";

function OtherChoice({
  id,
  label,
  value,
  options,
  optional,
  onChange,
}: {
  id: string;
  label: string;
  value: string;
  options: string[];
  optional?: string;
  onChange: (v: string) => void;
}): JSX.Element {
  const [typing, setTyping] = useState(false);
  const typed = typing || (value !== "" && !options.includes(value));
  if (options.length === 0) {
    return <input id={id} autoComplete="off" value={value} onChange={(e) => onChange(e.target.value.trim())} />;
  }
  return (
    <>
      <select
        id={id}
        value={typed ? other : value}
        onChange={(e) => {
          const choice = e.target.value;
          setTyping(choice === other);
          onChange(choice === other ? "" : choice);
        }}
      >
        <option value="" disabled={optional === undefined}>
          {optional ?? "Choose…"}
        </option>
        {options.map((o) => (
          <option key={o} value={o}>
            {o}
          </option>
        ))}
        <option value={other}>Other…</option>
      </select>
      {typed && (
        <input
          aria-label={`${label}, other`}
          autoComplete="off"
          value={value}
          onChange={(e) => onChange(e.target.value.trim())}
        />
      )}
    </>
  );
}

const typedOrSole = (typed: string, offered: string[]): string => (filled(typed) ? typed : (sole(offered) ?? ""));

function withChoices(
  entered: BuildForm,
  o: {
    osOffered: NodeOS[];
    usual: NodeOS | undefined;
    release: string;
    kubernetesVersion: string;
    diskStorages: string[];
    importStorages: string[];
  },
): BuildForm {
  return {
    ...entered,
    nodeOS:
      findNodeOS(o.osOffered, entered.nodeOS) === undefined && o.usual !== undefined
        ? nodeOSKey(o.usual)
        : entered.nodeOS,
    talosVersion: filled(entered.talosVersion) ? entered.talosVersion : o.release,
    kubernetesVersion: filled(entered.kubernetesVersion) ? entered.kubernetesVersion : o.kubernetesVersion,
    storage: typedOrSole(entered.storage, o.diskStorages),
    importStorage: typedOrSole(entered.importStorage, o.importStorages),
  };
}

function useKubeadmVersions(kubeadm: boolean, nodeOS: string): string[] {
  const [read, setRead] = useState<{ nodeOS: string; versions: string[] }>();
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      if (!kubeadm) {
        return;
      }
      let versions: string[] = [];
      try {
        ({ versions } = await api.versions("kubeadm", nodeOS === "" ? undefined : nodeOS));
      } catch {}
      if (current) {
        setRead({ nodeOS, versions });
      }
    }
    void load();
    return () => {
      current = false;
    };
  }, [kubeadm, nodeOS]);
  return kubeadm && read?.nodeOS === nodeOS ? read.versions : [];
}

function BuildDialog({
  nodeOSes,
  onClose,
  onStarted,
}: {
  nodeOSes: NodeOS[];
  onClose: () => void;
  onStarted: () => void;
}): JSX.Element {
  const [nodes, setNodes] = useState<PveNode[]>([]);
  const [storages, setStorages] = useState<Storage[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [touched, setTouched] = useState<ReadonlySet<keyof BuildForm>>(new Set());
  const usual = defaultNodeOS(nodeOSes);
  const [entered, setEntered] = useState<BuildForm>({
    distribution: "rke2",
    nodeOS: usual === undefined ? "" : nodeOSKey(usual),
    kubernetesVersion: "",
    talosVersion: "",
    node: "",
    storage: "",
    importStorage: "",
    isoStorage: "",
    cpuType: "",
    ssd: "",
    discard: "",
    ioThread: "",
    numa: "",
  });
  const set = <K extends keyof BuildForm>(k: K, v: BuildForm[K]): void => {
    setEntered((f) => ({ ...f, [k]: v }));
    setTouched((t) => new Set([...t, k]));
  };

  useEffect(() => {
    async function loadNodes(): Promise<void> {
      try {
        const n = await api.nodes();
        setNodes(n);
        const first = n.find((x) => x.online)?.node;
        if (filled(first)) {
          setEntered((f) => (f.node ? f : { ...f, node: first }));
        }
      } catch (err) {
        setError(errorMessage(err));
      }
    }
    async function loadStorages(): Promise<void> {
      try {
        setStorages(await api.storages());
      } catch (err) {
        setError(errorMessage(err));
      }
    }
    void loadNodes();
    void loadStorages();
  }, []);

  const onNode = (content: string): string[] =>
    storages.filter((s) => s.node === entered.node && s.content.includes(content)).map((s) => s.storage);
  const diskStorages = storages
    .filter((s) => s.node === entered.node && s.content.includes("images"))
    .toSorted((a, b) => Number(b.shared) - Number(a.shared))
    .map((s) => s.storage);
  const offline = offlineOf(nodes);
  const silent = nodes.filter((n) => unreachable(n));
  const away = [
    ...(offline.size > 0 ? [`${[...offline].join(", ")} offline`] : []),
    ...(silent.length > 0 ? [silentNodes(silent)] : []),
  ].join(", ");
  const talos = entered.distribution === "talos";
  const releases = useTalosReleases(talos);
  const kubernetesVersions = useKubeadmVersions(entered.distribution === "kubeadm", entered.nodeOS);
  const osOffered = forDistribution(nodeOSes, entered.distribution);
  const form = withChoices(entered, {
    osOffered,
    usual,
    release: releases ? releaseToMake(releases) : "",
    kubernetesVersion: touched.has("kubernetesVersion") ? "" : (kubernetesVersions[0] ?? ""),
    diskStorages,
    importStorages: onNode("import"),
  });
  const unshared = storages.some((s) => s.storage === form.storage && s.node === form.node && !s.shared);
  const problems = buildProblems(form);
  const shown = (k: keyof BuildForm): string | undefined => (touched.has(k) ? problems[k] : undefined);
  const releaseField = (id: string): JSX.Element => {
    if (!releases) {
      return loadingReleases(id);
    }
    const offered = offeredReleases(releases);
    if (offered.length === 0) {
      return <input id={id} value={form.talosVersion} onChange={(e) => set("talosVersion", e.target.value.trim())} />;
    }
    return (
      <select id={id} value={form.talosVersion} onChange={(e) => set("talosVersion", e.target.value)}>
        {offered.map((v) => (
          <option key={v} value={v}>
            {releaseLabel(releases, v)}
          </option>
        ))}
      </select>
    );
  };

  const start = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.createTemplate(buildRequest(form));
      onStarted();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };

  return (
    <Dialog
      title="Build template"
      onClose={onClose}
      onSubmit={() => {
        void start();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || Object.keys(problems).length > 0}>
            Build
          </button>
        </>
      }
    >
      <Field label="Distribution">
        {(id) => (
          <select
            id={id}
            value={form.distribution}
            onChange={(e) => {
              const distribution = e.target.value;
              if (oneOf(distributions, distribution)) {
                set("distribution", distribution);
              }
            }}
          >
            <option value="rke2">RKE2</option>
            <option value="k3s">k3s</option>
            <option value="kubeadm">kubeadm</option>
            <option value="talos">Talos</option>
          </select>
        )}
      </Field>
      {!talos && <NodeOSField nodeOSes={osOffered} value={form.nodeOS} onChange={(v) => set("nodeOS", v)} />}
      {talos && (
        <Field label="Talos release" hint={talosHint(releases)} error={shown("talosVersion")}>
          {releaseField}
        </Field>
      )}
      {form.distribution === "kubeadm" && (
        <Field label="Kubernetes version" error={shown("kubernetesVersion")}>
          {(id) => (
            <OtherChoice
              id={id}
              label="Kubernetes version"
              value={form.kubernetesVersion}
              options={kubernetesVersions}
              onChange={(v) => set("kubernetesVersion", v)}
            />
          )}
        </Field>
      )}
      <Field label="Proxmox VE node" error={shown("node")} hint={away === "" ? undefined : away}>
        {(id) => (
          <Choice
            id={id}
            value={form.node}
            options={nodes.filter((n) => n.online).map((n) => n.node)}
            onChoose={(v) => {
              setEntered((f) => ({
                ...f,
                node: v,
                storage: "",
                importStorage: "",
                isoStorage: "",
              }));
              setTouched((t) => new Set([...t, "node"]));
            }}
          />
        )}
      </Field>
      <Field
        label="Template disk"
        hint={
          unshared ? `Not shared, so clones start only on ${form.node}` : "Shared storage lets clones start on any node"
        }
        error={shown("storage")}
      >
        {(id) => <Choice id={id} value={form.storage} options={diskStorages} onChoose={(v) => set("storage", v)} />}
      </Field>
      <Field label="Downloaded image" info="Storage for the OS image." error={shown("importStorage")}>
        {(id) => (
          <Choice
            id={id}
            value={form.importStorage}
            options={onNode("import")}
            onChoose={(v) => set("importStorage", v)}
          />
        )}
      </Field>
      <Field label="Cloud-init image" info="Storage for the cloud-init ISO.">
        {(id) => (
          <Choice
            id={id}
            value={form.isoStorage}
            options={onNode("iso")}
            optional="First on the node"
            onChoose={(v) => set("isoStorage", v)}
          />
        )}
      </Field>
      <details className="advanced">
        <summary>Hardware</summary>
        <Field label="CPU type" error={shown("cpuType")}>
          {(id) => (
            <OtherChoice
              id={id}
              label="CPU type"
              value={form.cpuType}
              options={cpuTypes}
              optional="Keep newest build's"
              onChange={(v) => set("cpuType", v)}
            />
          )}
        </Field>
        {hardwareOptions.map(({ key, label }) => (
          <Field key={key} label={label}>
            {(id) => (
              <select
                id={id}
                value={form[key]}
                onChange={(e) => {
                  const choice = e.target.value;
                  if (oneOf(["", "on", "off"] as const, choice)) {
                    set(key, choice);
                  }
                }}
              >
                <option value="">Keep newest build&apos;s</option>
                <option value="on">On</option>
                <option value="off">Off</option>
              </select>
            )}
          </Field>
        ))}
      </details>
      <ErrorBox message={error} />
    </Dialog>
  );
}

function RolloutDialog({
  template: t,
  onClose,
  onDone,
}: {
  template: VMTemplate | undefined;
  onClose: () => void;
  onDone: () => void;
}): JSX.Element | null {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  if (t === undefined) {
    return null;
  }
  const start = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.rolloutTemplate(t.vmid);
      onDone();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Roll out ${t.line} (${t.vmid})`}
      onClose={onClose}
      onSubmit={() => {
        void start();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy}>
            Roll out
          </button>
        </>
      }
    >
      <p>Moves these clusters to {t.build ?? t.name} now. Each replaces its nodes one at a time.</p>
      <ul>
        {(t.rollout?.clusters ?? []).map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <ErrorBox message={error} />
    </Dialog>
  );
}

function DeleteDialog({
  template: t,
  onClose,
  onDeleted,
}: {
  template: VMTemplate;
  onClose: () => void;
  onDeleted: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [typed, setTyped] = useState("");
  const confirmed = typed.trim() === String(t.vmid);
  const remove = async (): Promise<void> => {
    if (!confirmed) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.deleteTemplate(t.vmid);
      onDeleted();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Delete template ${t.line} (${t.vmid})`}
      onClose={onClose}
      onSubmit={() => {
        void remove();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy || !confirmed}>
            Delete
          </button>
        </>
      }
    >
      <p>
        Deletes VM {t.vmid} on {t.node}. {undone}
      </p>
      <Field label={`Type ${t.vmid} to confirm`}>
        {(id) => <input id={id} autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}

function BuildCell({ t }: { t: VMTemplate }): JSX.Element {
  if (t.unused === true) {
    return <span className="muted">Not built here</span>;
  }
  return t.built === undefined ? (
    <span
      className="muted"
      title={t.tags.some((tag) => tag.startsWith("talos-")) ? "Made at setup, kept" : "Pinned to a release"}
    >
      {t.tags.some((tag) => tag.startsWith("talos-")) ? "Made once" : "Not rebuilt"}
    </span>
  ) : (
    <>
      <span className="nowrap">{dateTime(t.built)}</span>
      {t.older === true && (
        <>
          {" "}
          <Info about="older kernel">Its kernel is older than the previous build's, so no cluster moves to it.</Info>
        </>
      )}
    </>
  );
}
