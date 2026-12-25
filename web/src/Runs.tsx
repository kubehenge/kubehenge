import { useEffect, useRef, useSyncExternalStore, type JSX } from "react";

import { adminPath, type AdminView } from "./admin-views";
import { clusterPath, type View } from "./cluster-paths";
import { ranked, useClusterLabel, useFleet, type Fleet, type Standing } from "./fleet";
import { settingLabel } from "./plan-rows";
import { Link } from "./router";
import type { RunInfo } from "./types";
import { age, filled, ReadError, shortVersion, unknownCount } from "./ui";

/**
 * Where a run stands in the column: under way, under way but stopped coming, failed and waiting for
 * a look, or done lately.
 */
export type RunGroup = "running" | "stalled" | "failed" | "done";

/** A piece of work somewhere in the fleet or the appliance. */
export interface Run {
  key: string;
  group: RunGroup;
  title: string;
  what: string;
  /** How far a running run is, when it says. */
  phase?: string;
  /** When it began, for the clock beside it. */
  started?: string;
  state: Standing["state"];
  to: string;
  /** What the appliance or a cluster is doing, for a run the server reports. */
  kind?: RunInfo["kind"];
}

const runGroups: { group: RunGroup; label: string }[] = [
  { group: "running", label: "Running" },
  { group: "stalled", label: "Stalled" },
  { group: "failed", label: "Failed" },
  { group: "done", label: "Done" },
];

// The view of a cluster's page that shows each kind of run.
const runViews: Partial<Record<RunInfo["kind"], View>> = {
  "etcd-snapshot": "backups",
  "etcd-restore": "backups",
  backup: "backups",
  restore: "backups",
};

// Where the page of each kind of run sends its reader for more.
const places: Partial<Record<RunInfo["kind"], string>> = {
  "etcd-snapshot": "Open backups",
  "etcd-restore": "Open backups",
  backup: "Open backups",
  restore: "Open backups",
  change: "Open cluster",
};

// The page of Administration with the appliance's own work of each kind, where it is started again.
const adminPlaces: Partial<Record<RunInfo["kind"], { view: AdminView; place: string }>> = {
  template: { view: "templates", place: "Open templates" },
  "template-refresh": { view: "templates", place: "Open templates" },
  "appliance-upgrade": { view: "", place: "Open upgrades" },
};

/** runPath is the address of a run's page. */
export const runPath = (id: string): string => `/runs/${id}`;

/** runTitle names a run: a change by the settings it sets. */
export function runTitle(r: RunInfo): string {
  if (r.kind !== "change" || (r.settings ?? []).length === 0) {
    return r.what;
  }
  if (r.to !== undefined) {
    return `Upgrade Kubernetes to ${shortVersion(r.to)}`;
  }
  return `Change ${(r.settings ?? []).map((x) => settingLabel(x)).join(", ")}`;
}

/** useListedRun tells whether a link leads to a run the fleet lists, whose line the cluster's page shows. */
export function useListedRun(link: string | undefined): boolean {
  return useFleet()?.runs?.some((r) => runPath(r.id) === link) === true;
}

/** runView is where a run's work shows in the rest of the interface, and how a link there reads. */
export function runView(r: RunInfo): { to: string; place: string } {
  if (r.cluster === undefined) {
    const admin = adminPlaces[r.kind];
    return admin === undefined
      ? { to: adminPath("management"), place: "Open Administration" }
      : { to: adminPath(admin.view), place: admin.place };
  }
  return {
    to: clusterPath(r.namespace ?? "", r.cluster, runViews[r.kind] ?? ""),
    place: places[r.kind] ?? "Open cluster",
  };
}

// The appliance's runs carry no cluster. Each names what it works on.
const applianceTitles: Partial<Record<RunInfo["kind"], string>> = {
  "management-cluster": "Management cluster",
  template: "Templates",
  "template-refresh": "Templates",
  "appliance-upgrade": "Appliance",
};

// described is what a run does and, once it ended, how and when. A failure's message stays on the
// run's page, out of the narrow column.
function described(r: RunInfo): string {
  const what = runTitle(r);
  if (r.state === "running" || r.state === "stalled") {
    return what;
  }
  const when = r.finished === undefined ? "" : `, ${age(r.finished)} ago`;
  return `${what}${r.state === "failed" ? " failed" : ""}${when}`;
}

const groupOf: Record<RunInfo["state"], RunGroup> = {
  running: "running",
  stalled: "stalled",
  failed: "failed",
  succeeded: "done",
};
const stateOf: Record<RunInfo["state"], Standing["state"]> = {
  running: "progress",
  stalled: "warning",
  failed: "error",
  succeeded: "ok",
};

function fromServer(r: RunInfo, label: (c: { namespace: string; name: string }) => string): Run {
  const ns = r.namespace ?? "";
  const cluster = r.cluster ?? "";
  const onCluster = cluster !== "";
  return {
    key: r.id,
    group: groupOf[r.state],
    title: onCluster ? label({ namespace: ns, name: cluster }) : (applianceTitles[r.kind] ?? "Appliance"),
    what: described(r),
    ...(r.state === "running" && r.phase !== undefined && { phase: r.phase }),
    ...(r.state === "running" && r.started !== undefined && { started: r.started }),
    state: stateOf[r.state],
    to: runPath(r.id),
    kind: r.kind,
  };
}

/**
 * useRuns is the work under way and lately finished: the changes the fleet's clusters show, then
 * what the appliance and the clusters' snapshots, backups and restores report.
 */
export function useRuns(): Run[] {
  const fleet = useFleet();
  const label = useClusterLabel();
  const runs = fleet?.runs ?? [];
  // A change made here is followed by its own run. The fleet's standing says the same in less.
  const followed = new Set(
    runs
      .filter((r) => r.kind === "change" && (r.state === "running" || r.state === "stalled"))
      .map((r) => `${r.namespace}/${r.cluster}`),
  );
  // A creation, or a change made with kubectl, whose machines stopped coming shows as stalled too.
  const changes: Run[] = ranked(fleet?.clusters ?? [], fleet?.health)
    .filter(
      ({ cluster: c, standing }) =>
        (standing.group === "running" || filled(c.stalled)) && !followed.has(`${c.namespace}/${c.name}`),
    )
    .map(({ cluster: c, standing: s }) => {
      const run: Run = {
        key: `${c.namespace}/${c.name}`,
        group: filled(c.stalled) ? "stalled" : "running",
        title: label(c),
        what: s.reason,
        state: s.state,
        to: clusterPath(c.namespace, c.name, s.view),
      };
      return run;
    });
  return [...changes, ...runs.map((r) => fromServer(r, label))];
}

/** worstRun is the status dot's state for the runs: a failure over a stall over work under way. */
export function worstRun(runs: Run[]): "error" | "warning" | "progress" | "idle" {
  if (runs.some((r) => r.group === "failed")) {
    return "error";
  }
  if (runs.some((r) => r.group === "stalled")) {
    return "warning";
  }
  return runs.some((r) => r.group === "running") ? "progress" : "idle";
}

/** hasRuns tells whether the runs panel has anything to show: runs, or why they were not read. */
export function hasRuns(runs: Run[], fleet: Fleet | null): boolean {
  return runs.length > 0 || fleet?.runsRead.error !== undefined;
}

const sheetQuery = "(width < 1100px)";

/** useCovered tells whether the runs panel, when open, is a sheet over the whole page, as the stylesheet makes it below 1100px. */
export function useCovered(open: boolean): boolean {
  const narrow = useSyncExternalStore(
    (notify) => {
      const query = window.matchMedia(sheetQuery);
      query.addEventListener("change", notify);
      return () => query.removeEventListener("change", notify);
    },
    () => window.matchMedia(sheetQuery).matches,
  );
  return open && narrow;
}

const runsToggle = (): HTMLElement | null => document.querySelector<HTMLElement>(".runs-toggle");

/** RunsPanel is the menu under the Runs button: the work under way and lately finished. */
export function RunsPanel({ runs, onFold }: { runs: Run[]; onFold: () => void }): JSX.Element {
  const fleet = useFleet();
  const head = useRef<HTMLHeadingElement>(null);
  const sheet = useCovered(true);
  // A sheet covers the page, so the focus moves into it on opening and back to the button on folding.
  useEffect(() => {
    if (sheet) {
      head.current?.focus();
    }
  }, [sheet]);
  const running = runs.filter((r) => r.group === "running").length;
  const stalled = runs.filter((r) => r.group === "stalled").length;
  // Until the runs are read, the clusters' own changes are all that shows, so no count holds.
  const unread = fleet?.runs === undefined;
  let count = `${running} running${stalled > 0 ? `, ${stalled} stalled` : ""}`;
  if (unread) {
    count = fleet?.runsRead.error === undefined ? "Loading…" : unknownCount;
  }
  // Escape folds the menu and gives the focus back to the button that opens it, unless a dialog or menu above it takes the key.
  useEffect(() => {
    const onKey = (e: KeyboardEvent): void => {
      if (e.key !== "Escape" || e.defaultPrevented || document.querySelector("dialog[open], :popover-open") !== null) {
        return;
      }
      onFold();
      runsToggle()?.focus();
    };
    // A press anywhere else closes the menu, as it does any menu. The button toggles it itself.
    const onPress = (e: PointerEvent): void => {
      const at = e.target instanceof Element ? e.target : null;
      if (at !== null && at.closest("aside.runs, .runs-toggle") === null) {
        onFold();
      }
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("pointerdown", onPress);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("pointerdown", onPress);
    };
  }, [onFold]);
  return (
    <aside className="runs" aria-label="Runs">
      <div className="runs-head">
        <h2 ref={head} tabIndex={-1}>
          Runs <span className="count">{count}</span>
        </h2>
        <button
          type="button"
          aria-label="Hide runs"
          title="Hide runs (T R)"
          onClick={() => {
            onFold();
            runsToggle()?.focus();
          }}
        >
          Hide
        </button>
      </div>
      {fleet !== null && <ReadError read={fleet.runsRead} />}
      {runGroups.map(({ group, label }) => {
        const members = runs.filter((r) => r.group === group);
        if (members.length === 0) {
          return null;
        }
        return (
          <section key={group} className={`runs-group runs-${group}`} aria-label={`Runs ${label.toLowerCase()}`}>
            <h3>{label}</h3>
            <ul>
              {members.map((r) => (
                <li key={r.key}>
                  <Link to={r.to} className="run" onClick={onFold}>
                    <span className={`dot dot-${r.state}`} aria-hidden="true" />
                    <span className="run-title">{r.title}</span>
                    <span className="run-what">{r.what}</span>
                    {r.phase !== undefined && <span className="run-what">{r.phase}</span>}
                  </Link>
                </li>
              ))}
            </ul>
          </section>
        );
      })}
    </aside>
  );
}
