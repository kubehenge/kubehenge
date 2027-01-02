import { useContext, useEffect, useState, type JSX, type ReactNode } from "react";
import { createPortal } from "react-dom";

import { api, ApiError, httpPreconditionFailed } from "./api";
import { clusterPath } from "./cluster-paths";
import { changeLines, effects, planRows, scaleText, settingsOfRow, shownChanges, worstEffect } from "./plan-rows";
import { DockContext, navigate, useQuery } from "./router";
import { keep, readKept, StagingContext, useStaging, type Staging } from "./staging-context";
import type { ChangeRequest, Cluster, ClusterClass } from "./types";
import { Dialog, ErrorBox, errorMessage } from "./ui";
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

const changedMeanwhile = "Someone changed the cluster meanwhile, so the plan is gone.";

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
  const [dropped, setDropped] = useState<string>();
  const outdated = (err: unknown): boolean => {
    if (!(err instanceof ApiError) || err.status !== httpPreconditionFailed) {
      return false;
    }
    replaceStaged(undefined);
    setDropped(changedMeanwhile);
    onApplied();
    return true;
  };
  const replan = async (all: ChangeRequest | undefined, generation: number): Promise<void> => {
    setDropped(undefined);
    if (all === undefined) {
      replaceStaged(undefined);
      return;
    }
    try {
      const plan = await api.plan({ ...c, generation }, all);
      replaceStaged(plan.changes.length === 0 ? undefined : { req: all, plan, generation });
    } catch (err) {
      outdated(err);
      throw err;
    }
  };
  const staging: Staging = {
    staged,
    dropped,
    stage: (req) => replan(merged(staged?.req ?? {}, req), staged?.generation ?? c.generation),
    remove: (setting) =>
      staged === undefined ? Promise.resolve() : replan(withoutRow(staged.req, setting), staged.generation),
    discard: () => replaceStaged(undefined),
    apply: async () => {
      if (staged === undefined) {
        return;
      }
      try {
        await api.change({ ...c, generation: staged.generation }, staged.req);
      } catch (err) {
        if (outdated(err)) {
          return;
        }
        throw err;
      }
      replaceStaged(undefined);
      onApplied();
    },
  };
  return <StagingContext value={staging}>{children}</StagingContext>;
}

export function DroppedNote(): JSX.Element {
  return <ErrorBox message={useStaging()?.dropped} />;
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
        const classes = await api.classes(c.location);
        setCls(classes.find((x) => x.name === className));
      } catch {}
    }
    void load();
  }, [className, c.location]);
  const { staged } = staging;
  const checks = useChecks({ before: c, after: staged?.plan.cluster ?? c, version: staged?.req.version });
  const [acceptedFor, setAcceptedFor] = useState<string>();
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
  const stopped = stillChecking(checks) || blocked(checks) || (risky && !accepted);
  const drop = async (setting: string): Promise<void> => {
    setError(undefined);
    try {
      await staging.remove(setting);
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
      await staging.apply();
      onClose();
    } catch (err) {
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
          <button type="submit" className="primary" disabled={busy || stopped}>
            Apply
          </button>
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
                // oxlint-disable-next-line react/no-array-index-key
                <tr key={`${change.setting}-${r.label}-${i}`}>
                  <th scope="row">{r.label}</th>
                  <td data-label="Now">{r.now}</td>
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
      <ErrorBox message={error} />
    </Dialog>
  );
}
