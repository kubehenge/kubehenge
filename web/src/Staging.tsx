import { useContext, useEffect, useState, type JSX, type ReactNode } from "react";
import { createPortal } from "react-dom";

import { api, ApiError, httpPreconditionFailed, sendAgain } from "./api";
import { clusterPath } from "./cluster-paths";
import { changeLines, effects, planRows, scaleText, settingsOfRow, shownChanges, worstEffect } from "./plan-rows";
import { DockContext, navigate, useQuery } from "./router";
import { keep, readKept, StagingContext, useStaging, type Staging } from "./staging-context";
import type { ChangeRequest, Cluster, ClusterClass, Plan } from "./types";
import { Dialog, ErrorBox, errorMessage, PlanTheirs, replacedBy, Submit } from "./ui";
import { Accept, blocked, type Check, ChecksList, needsAccepting, stillChecking, useChecks } from "./Upgrade";

const requestKeys = [
  "version",
  "controlPlaneReplicas",
  "workerPools",
  "pools",
  "autoscaling",
  "controlPlaneTimeouts",
] as const;

function without(req: ChangeRequest, setting: string): ChangeRequest | undefined {
  const out: ChangeRequest = { ...req };
  const key = requestKeys.find((k) => k === setting);
  if (key === undefined) {
    const { [setting]: _gone, ...rest } = out.variables ?? {};
    if (Object.keys(rest).length === 0) {
      delete out.variables;
    } else {
      out.variables = rest;
    }
  } else {
    delete out[key];
  }
  return Object.keys(out).length === 0 ? undefined : out;
}

const withoutRow = (req: ChangeRequest | undefined, setting: string): ChangeRequest | undefined =>
  settingsOfRow(setting).reduce<ChangeRequest | undefined>((r, s) => (r === undefined ? r : without(r, s)), req);

function mergedPools(
  a: NonNullable<ChangeRequest["pools"]>,
  b: NonNullable<ChangeRequest["pools"]>,
): NonNullable<ChangeRequest["pools"]> {
  const out = { ...a };
  for (const [name, change] of Object.entries(b)) {
    const was = out[name];
    out[name] = change === null || was === null || was === undefined ? change : { ...was, ...change };
  }
  return out;
}

export function merged(a: ChangeRequest, b: ChangeRequest): ChangeRequest {
  const out: ChangeRequest = {};
  const version = b.version ?? a.version;
  if (version !== undefined) {
    out.version = version;
  }
  const controlPlane = b.controlPlaneReplicas ?? a.controlPlaneReplicas;
  if (controlPlane !== undefined) {
    out.controlPlaneReplicas = controlPlane;
  }
  if (a.workerPools !== undefined || b.workerPools !== undefined) {
    out.workerPools = { ...a.workerPools, ...b.workerPools };
  }
  if (a.autoscaling !== undefined || b.autoscaling !== undefined) {
    out.autoscaling = { ...a.autoscaling, ...b.autoscaling };
  }
  if (a.pools !== undefined || b.pools !== undefined) {
    out.pools = mergedPools(a.pools ?? {}, b.pools ?? {});
  }
  const timeouts = b.controlPlaneTimeouts ?? a.controlPlaneTimeouts;
  if (timeouts !== undefined) {
    out.controlPlaneTimeouts = timeouts;
  }
  if (a.variables !== undefined || b.variables !== undefined) {
    out.variables = { ...a.variables, ...b.variables };
  }
  return out;
}

type Staged = NonNullable<Staging["staged"]>;

const settingsIn = (req: ChangeRequest): string[] => [
  ...requestKeys.filter((k) => req[k] !== undefined),
  ...Object.keys(req.variables ?? {}),
];

const onlySetting = (req: ChangeRequest, setting: string): ChangeRequest =>
  settingsIn(req)
    .filter((s) => s !== setting)
    .reduce<ChangeRequest>((r, s) => without(r, s) ?? {}, req);

const seenOn = (shown: Cluster, req: ChangeRequest): Record<string, string> =>
  Object.fromEntries(settingsIn(req).map((s) => [s, replacedBy(shown, onlySetting(req, s))]));

function stagedOn(
  { shown, c, was }: { shown: Cluster; c: Cluster; was: Staged | undefined },
  req: ChangeRequest,
  plan: Plan,
): Staged | undefined {
  if (plan.changes.length === 0) {
    return undefined;
  }
  const now = seenOn(shown, req);
  const before = Object.fromEntries(Object.entries(seenOn(c, req)).map(([s, value]) => [s, was?.seen[s] ?? value]));
  const changing = new Set(plan.changes.map((change) => change.setting));
  const clashes = new Set(was?.clashes);
  for (const [setting, value] of Object.entries(now)) {
    if (shown !== c && before[setting] !== value) {
      clashes.add(setting);
    }
  }
  return {
    req,
    plan,
    generation: shown.generation,
    seen: shown === c ? before : now,
    clashes: [...clashes].filter((s) => changing.has(s)),
  };
}

const sawAll = (was: Staged, next: Staged): boolean =>
  next.plan.changes.every(
    (n) =>
      next.seen[n.setting] === was.seen[n.setting] &&
      was.plan.changes.some((w) => w.setting === n.setting && w.effect === n.effect),
  );

const outdated = (err: unknown): boolean => err instanceof ApiError && err.status === httpPreconditionFailed;

export function StagingProvider({
  cluster: c,
  onApplied,
  children,
}: {
  cluster: Cluster;
  onApplied: () => void;
  children: ReactNode;
}): JSX.Element {
  const [staged, setStaged] = useState<Staging["staged"]>(() => readKept(c));
  const replaceStaged = (next: Staging["staged"]): void => {
    keep(c, next);
    setStaged(next);
  };
  const caughtUp = (req: ChangeRequest, was: Staged | undefined): Promise<Staged | undefined> =>
    sendAgain(async () => {
      const newest = await api.cluster(c.namespace, c.name);
      const plan = await api.plan(newest, req);
      onApplied();
      return stagedOn({ shown: newest, c, was }, req, plan);
    });
  const replan = async (all: ChangeRequest | undefined, was: Staged | undefined): Promise<void> => {
    if (all === undefined) {
      replaceStaged(undefined);
      return;
    }
    try {
      const plan = await api.plan({ ...c, generation: was?.generation ?? c.generation }, all);
      const next = stagedOn({ shown: c, c, was }, all, plan);
      replaceStaged(next && { ...next, generation: was?.generation ?? c.generation });
    } catch (err) {
      if (!outdated(err)) {
        throw err;
      }
      replaceStaged(await caughtUp(all, was));
    }
  };
  const staging: Staging = {
    staged,
    stage: (req) => replan(merged(staged?.req ?? {}, req), staged),
    remove: (setting) => (staged === undefined ? Promise.resolve() : replan(withoutRow(staged.req, setting), staged)),
    discard: () => replaceStaged(undefined),
    apply: async (accepted) => {
      if (staged === undefined) {
        return true;
      }
      let current = staged;
      return sendAgain(async () => {
        try {
          await api.change({ ...c, generation: current.generation }, { ...current.req, ...accepted });
        } catch (err) {
          if (!outdated(err)) {
            throw err;
          }
          const next = await caughtUp(current.req, current);
          replaceStaged(next);
          if (next !== undefined && sawAll(current, next)) {
            current = next;
            throw err;
          }
          return next === undefined;
        }
        replaceStaged(undefined);
        onApplied();
        return true;
      });
    },
  };
  return <StagingContext value={staging}>{children}</StagingContext>;
}

export function StagedBar({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const staging = useStaging();
  const [reviewing, setReviewing] = useState(false);
  const [discarding, setDiscarding] = useState(false);
  const dock = useContext(DockContext);
  const asked = useQuery("review");
  const closeReview = (): void => {
    setReviewing(false);
    if (asked !== null) {
      navigate(window.location.pathname, true);
    }
  };
  if (staging?.staged === undefined) {
    return null;
  }
  const { changes } = staging.staged.plan;
  const lines = [...new Set(changeLines({ before: c, after: staging.staged.plan.cluster }, shownChanges(changes)))];
  const listed = 2;
  const worst = worstEffect(changes);
  const scaled = worst === "scales" ? scaleText(c, staging.staged.plan.cluster) : undefined;
  const bar = (
    <section className="staged" aria-label="Plan">
      <div className="staged-body">
        <strong>
          {lines.length} {lines.length === 1 ? "change" : "changes"} in the plan
        </strong>
        <span className="staged-effect">{scaled ?? effects[worst]}</span>
        <ul className="staged-lines">
          {lines.slice(0, listed).map((line) => (
            <li key={line} title={line}>
              {line}
            </li>
          ))}
          {lines.length > listed && <li className="staged-more">and {lines.length - listed} more</li>}
        </ul>
      </div>
      <div className="staged-actions">
        <button type="button" onClick={() => setDiscarding(true)}>
          Discard
        </button>
        <button type="button" className="primary" onClick={() => setReviewing(true)}>
          Review plan
        </button>
      </div>
      {discarding && (
        <Dialog
          title="Discard plan"
          onClose={() => setDiscarding(false)}
          onSubmit={() => {
            staging.discard();
            setDiscarding(false);
          }}
          actions={
            <>
              <button type="button" onClick={() => setDiscarding(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" data-local>
                Discard plan
              </button>
            </>
          }
        >
          <p>
            {lines.length === 1 ? "The change is" : `All ${lines.length} changes are`} dropped and nothing is applied.
          </p>
        </Dialog>
      )}
      {(reviewing || asked !== null) && <PlanDialog cluster={c} staging={staging} onClose={closeReview} />}
    </section>
  );
  return dock === null ? bar : createPortal(bar, dock);
}

function planWarnings(warnings: string[], checks: Check[]): string[] {
  const said: string[] = [];
  if (checks.some((ch) => ch.what === "Memory" && ch.state === "error")) {
    said.push("These machines need");
  }
  if (checks.some((ch) => ch.what === "Pods" && ch.text.endsWith("would be refused"))) {
    said.push("Pods: ");
  }
  if (checks.some((ch) => ch.what === "Pods")) {
    said.push("Running pods were not checked");
  }
  if (checks.some((ch) => ch.what === "CIS hardening")) {
    said.push("CIS hardening off:");
  }
  return warnings.filter((w) => !said.some((start) => w.startsWith(start)));
}

function useRefusedPods(checks: Check[]): {
  reading: boolean;
  waits: boolean;
  sent: ChangeRequest | undefined;
  tick: JSX.Element | null;
} {
  const [acceptedPods, setAcceptedPods] = useState<string>();
  const pods = checks.find((ch) => ch.what === "Pods");
  const reading = pods?.state === "progress";
  if (pods?.text.endsWith("would be refused") !== true) {
    return { reading, waits: false, sent: undefined, tick: null };
  }
  const refused = pods.detail?.join("\n") ?? pods.text;
  const accepted = acceptedPods === refused;
  const tick = (
    <label className="accept">
      <input
        type="checkbox"
        checked={accepted}
        onChange={(e) => setAcceptedPods(e.target.checked ? refused : undefined)}
      />
      Accept refused pods
    </label>
  );
  return { reading, waits: !accepted, sent: { acceptRefusedPods: true }, tick };
}

function PlanDialog({
  cluster: c,
  staging,
  onClose,
}: {
  cluster: Cluster;
  staging: Staging;
  onClose: () => void;
}): JSX.Element | null {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [cls, setCls] = useState<ClusterClass>();
  const className = c.class;
  useEffect(() => {
    async function load(): Promise<void> {
      try {
        const classes = await api.classes();
        setCls(classes.find((x) => x.name === className));
      } catch {}
    }
    void load();
  }, [className]);
  const { staged } = staging;
  const [failed, setFailed] = useState(0);
  const checks = useChecks({ before: c, after: staged?.plan.cluster ?? c, version: staged?.req.version, failed });
  const [acceptedFor, setAcceptedFor] = useState<string>();
  const pods = useRefusedPods(checks);
  if (staged === undefined) {
    return null;
  }
  const { plan } = staged;
  const rows = shownChanges(plan.changes);
  const answers = checks
    .filter((ch) => ch.what !== "Backup" && ch.informs !== true)
    .map((ch) => `${ch.what}: ${ch.state} ${ch.text}`)
    .join("\n");
  const accepted = acceptedFor === answers;
  const risky = needsAccepting(checks);
  const checking = stillChecking(checks) || pods.reading;
  const stopped = checking || blocked(checks) || (risky && !accepted) || pods.waits;
  let notYet: string | undefined;
  if (checking) {
    notYet = "Checks are running";
  } else if (blocked(checks)) {
    notYet = "Fix what is marked above";
  } else if (stopped) {
    notYet = "Tick the box above first";
  }
  const drop = async (setting: string): Promise<void> => {
    setError(undefined);
    try {
      await staging.remove(setting);
      if (rows.length === 1) {
        onClose();
      }
    } catch (err) {
      setError(errorMessage(err));
    }
  };
  const apply = async (): Promise<void> => {
    if (stopped) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      if (await staging.apply(pods.sent)) {
        onClose();
      }
    } catch (err) {
      setFailed((n) => n + 1);
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      title="Review plan"
      onClose={onClose}
      onSubmit={() => {
        void apply();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Keep in plan
          </button>
          <Submit busy={busy} problem={notYet}>
            Apply
          </Submit>
        </>
      }
    >
      <div className="scroll">
        <table className="grid plan stack">
          <thead>
            <tr>
              <th>Setting</th>
              <th>Now</th>
              <th>After</th>
              <th>Machines</th>
              {rows.length > 1 && <th>Plan</th>}
            </tr>
          </thead>
          <tbody>
            {rows.flatMap((change) =>
              planRows({ before: c, after: plan.cluster }, [change], cls).map((r, i) => (
                <tr
                  // oxlint-disable-next-line react/no-array-index-key
                  key={`${change.setting}-${r.label}-${i}`}
                  className={staged.clashes.includes(change.setting) ? "clashed" : undefined}
                >
                  <th scope="row">{r.label}</th>
                  <td data-label="Now">
                    {r.now}
                    {staged.clashes.includes(change.setting) && (
                      <PlanTheirs
                        cluster={c}
                        onUse={() => {
                          void drop(change.setting);
                        }}
                      />
                    )}
                  </td>
                  <td data-label="After">{r.after}</td>
                  <td data-label="Machines" className={r.effect === "none" ? "muted" : "plan-replaces"}>
                    {r.machines ?? (r.effect === undefined ? "" : effects[r.effect])}
                  </td>
                  {rows.length > 1 && (
                    <td data-label="Plan">
                      {i === 0 && (
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => {
                            void drop(change.setting);
                          }}
                        >
                          Remove
                        </button>
                      )}
                    </td>
                  )}
                </tr>
              )),
            )}
          </tbody>
        </table>
      </div>
      {planWarnings(plan.warnings ?? [], checks).map((w) => (
        <p key={w} className="warning">
          {w}
        </p>
      ))}
      <ChecksList checks={checks} healthPath={clusterPath(c.namespace, c.name, "health")} label="Before applying" />
      <Accept
        checks={checks}
        verb={staged.req.version === undefined ? "Apply" : "Upgrade"}
        required={risky}
        accepted={accepted}
        onChange={(yes) => {
          setAcceptedFor(yes ? answers : undefined);
        }}
      />
      {pods.tick}
      <ErrorBox message={error} />
    </Dialog>
  );
}
