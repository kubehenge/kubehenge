import { useCallback, useEffect, useMemo, useRef, useState, type JSX } from "react";

import { createNeeds, GateButton } from "./blocked";
import { backsUp, clonePath, clusterActions, clusterPath, intentPath, type Intent } from "./cluster-paths";
import { FirstCluster } from "./FirstCluster";
import {
  PendingDeletions,
  PodsNote,
  CreateButton,
  FleetProvider,
  fleetKey,
  groupLabel,
  groups,
  hasKeptPlan,
  healthReadAt,
  ranked,
  shownVersion,
  useClusterLabel,
  useFleet,
  type Group,
  type Standing,
} from "./fleet";
import { FleetNotices, ManagementLink } from "./ManagementHealth";
import { score } from "./Palette";
import { Link } from "./router";
import type { Cluster, FleetHealth, Usage } from "./types";
import {
  dateTime,
  ReadError,
  Skeleton,
  Status,
  age,
  distributionName,
  filled,
  shortVersion,
  unknownCount,
  RowMenu,
} from "./ui";

export function ClusterList({
  canCreate,
  canManage = false,
}: {
  canCreate?: boolean | undefined;
  canManage?: boolean;
}): JSX.Element {
  const fleet = useFleet();
  // Opening the list shows the fleet as it is now, not as the console last read it.
  const readBefore = useRef(fleet?.clusters !== undefined);
  const reload = fleet?.reload;
  useEffect(() => {
    if (readBefore.current) {
      void reload?.();
    }
  }, [reload]);
  // The console reads the fleet for the rail beside the list. On its own the list reads it itself.
  return fleet === null ? (
    <FleetProvider>
      <FleetList canCreate={canCreate} canManage={canManage} />
    </FleetProvider>
  ) : (
    <FleetList canCreate={canCreate} canManage={canManage} />
  );
}

function FleetList({ canCreate, canManage }: { canCreate: boolean | undefined; canManage: boolean }): JSX.Element {
  const fleet = useFleet();
  const clusters = fleet?.clusters;
  const error = fleet?.error;
  const refused = canCreate === false;
  const first = clusters?.length === 0;

  const listed = (shown: Cluster[]): JSX.Element =>
    shown.length === 0 ? (
      <FirstCluster canCreate={canCreate} canManage={canManage} createNeeds={createNeeds} />
    ) : (
      <>
        {fleet !== null && (
          <ReadError read={fleet.healthRead} readAt={fleet.healthRead.stale ? healthReadAt(fleet.health) : undefined} />
        )}
        <Clusters
          cloneable={!refused}
          clusters={shown}
          found={fleet?.health}
          failed={fleet?.healthRead.error !== undefined}
        />
      </>
    );
  // Without the clusters, administrators get the management cluster's page, which works without them.
  const body = (): JSX.Element | null => {
    if (clusters !== undefined) {
      return listed(clusters);
    }
    if (error !== undefined) {
      return canManage ? (
        <div className="pad unread">
          <ManagementLink />
        </div>
      ) : null;
    }
    return <Skeleton rows={6} />;
  };
  // What the tab kept from before a refresh shows greyed until it is read again.
  const kept = fleet?.kept === true && clusters !== undefined;
  const greyed = kept || ((fleet?.stale === true || fleet?.healthRead.stale === true) && clusters !== undefined);
  return (
    <>
      <PendingDeletions named />
      {canManage && (
        <div className="fleet-notices">
          <FleetNotices />
        </div>
      )}
      <section className={greyed ? "panel fleet-kept" : "panel"} aria-busy={kept}>
        <div className="toolbar">
          <h2>Clusters</h2>
          <span className="spacer" />
          {!first && <CreateButton refused={refused} title={refused ? createNeeds : undefined} />}
        </div>
        {refused && !first && (
          <p className="muted pad" id="create-needs">
            {createNeeds}
          </p>
        )}
        {fleet !== null && <ReadError read={fleet} readAt={fleet.stale ? healthReadAt(fleet.health) : undefined} />}
        {body()}
      </section>
    </>
  );
}

type SortKey = "status" | "name" | "version" | "age";

interface Sort {
  key: SortKey;
  descending: boolean;
}

// The list's filter, group and order live in the address, so a filtered fleet can be shared.
function readView(): { query: string; show: Group | ""; sort: Sort } {
  const p = new URLSearchParams(window.location.search);
  const show = groups.find((g) => g.group === p.get("show"))?.group ?? "";
  const key = (["status", "name", "version", "age"] as const).find((k) => k === p.get("sort")) ?? "status";
  return { query: p.get("q") ?? "", show, sort: { key, descending: p.get("order") === "desc" } };
}

function writeView(query: string, show: Group | "", sort: Sort): void {
  const p = new URLSearchParams();
  if (query !== "") {
    p.set("q", query);
  }
  if (show !== "") {
    p.set("show", show);
  }
  if (sort.key !== "status" || sort.descending) {
    p.set("sort", sort.key);
    p.set("order", sort.descending ? "desc" : "asc");
  }
  const search = p.size > 0 ? `?${p.toString()}` : "";
  if (search !== window.location.search) {
    window.history.replaceState(window.history.state, "", `${window.location.pathname}${search}`);
  }
}

const byVersion = new Intl.Collator(undefined, { numeric: true });

// hostsOf is the Proxmox VE hosts a cluster's VMs run on, by name.
function hostsOf(c: Cluster): string[] {
  return (c.hosts ?? []).toSorted((a, b) => byVersion.compare(a, b));
}

const hostsShown = 3;

// shownHosts puts the hosts the filter matches first, so that a match is never hidden behind "+N".
function shownHosts(hosts: string[], query: string): { names: string[]; more: number } {
  const hit = (h: string): boolean => query !== "" && score(query, h) >= 0;
  const ordered = [...hosts.filter((h) => hit(h)), ...hosts.filter((h) => !hit(h))];
  return { names: ordered.slice(0, hostsShown), more: Math.max(0, ordered.length - hostsShown) };
}

// rowText is what the filter searches: only words the row shows, so that a match can always be seen.
function rowText(c: Cluster, s: Standing): string {
  return [
    `${c.namespace}/${c.name}`,
    shortVersion(c.running ?? c.version),
    distributionName(c.distribution),
    c.talos ? `Talos ${c.talos.version}` : "",
    s.verdict,
    s.reason,
    c.paused === true ? "Paused" : "",
    backsUp(c) ? "" : "No backups",
    hasKeptPlan(c) ? "Changes in the plan" : "",
    c.endpoint ?? "",
    ...hostsOf(c),
    `${c.controlPlane.ready}/${c.controlPlane.desired} ${c.workers.ready}/${c.workers.desired}`,
  ].join(" ");
}

function matches(query: string, r: { cluster: Cluster; standing: Standing }): boolean {
  return score(query, rowText(r.cluster, r.standing)) >= 0;
}

function Hosts({ hosts, query }: { hosts: string[]; query: string }): JSX.Element | null {
  const [all, setAll] = useState(false);
  const { names, more } = shownHosts(hosts, query);
  if (names.length === 0) {
    return null;
  }
  return (
    <>
      <span className="id">{(all ? hosts : names).join(", ")}</span>
      {more > 0 && (
        <button type="button" className="hosts-more" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? "Less" : `+${String(more)}`}
        </button>
      )}
    </>
  );
}

// The share in use, as a whole percentage.
const percentOfOne = 100;
const percent = (used: number, of: number): string => `${String(Math.round((percentOfOne * used) / of))}%`;

function Use({ usage: u }: { usage: Usage | undefined }): JSX.Element | string {
  if (u === undefined) {
    return unknownCount;
  }
  return (
    <>
      <div>CPU {percent(u.cpu, u.cores)}</div>
      <div>Memory {percent(u.memory, u.maxMemory)}</div>
    </>
  );
}

function lastBackup(c: Cluster, h: FleetHealth | undefined): JSX.Element | string {
  if (!c.deleting && !backsUp(c)) {
    return <Status state="warning" text="No backups" />;
  }
  if (h?.backups === undefined) {
    return unknownCount;
  }
  return h.backups.last === undefined ? "None yet" : `${age(h.backups.last)} ago`;
}

function SortHeader({
  label,
  by,
  sort,
  onSort,
  className,
}: {
  label: string;
  by: SortKey;
  sort: Sort;
  onSort: (s: Sort) => void;
  className?: string;
}): JSX.Element {
  const on = sort.key === by;
  const direction = sort.descending ? "descending" : "ascending";
  const mark = sort.descending ? "↓" : "↑";
  return (
    <th className={className} aria-sort={on ? direction : undefined}>
      <button type="button" className="sort" onClick={() => onSort({ key: by, descending: on && !sort.descending })}>
        {label}
        <span className="sort-mark" aria-hidden="true">
          {on ? mark : ""}
        </span>
      </button>
    </th>
  );
}

function Clusters({
  cloneable,
  clusters,
  found,
  failed,
}: {
  cloneable: boolean;
  clusters: Cluster[];
  found: Map<string, FleetHealth> | undefined;
  failed: boolean;
}): JSX.Element {
  const [query, setQuery] = useState(() => readView().query);
  const [show, setShow] = useState<Group | "">(() => readView().show);
  const [sort, setSort] = useState<Sort>(() => readView().sort);
  useEffect(() => writeView(query, show, sort), [query, show, sort]);

  const rows = useMemo(() => {
    const all = ranked(clusters, found, failed);
    const rank = new Map(all.map((r, i) => [fleetKey(r.cluster), i]));
    const typed = all.filter((r) => matches(query, r));
    const counts = new Map<Group, number>(
      groups.map((g) => [g.group, typed.filter((r) => r.standing.group === g.group).length]),
    );
    const shown = typed.filter((r) => show === "" || r.standing.group === show);
    const orders: Record<SortKey, (a: Cluster, b: Cluster) => number> = {
      name: (a, b) => fleetKey(a).localeCompare(fleetKey(b)),
      version: (a, b) => byVersion.compare(a.version, b.version),
      age: (a, b) => Date.parse(b.created) - Date.parse(a.created),
      status: (a, b) => (rank.get(fleetKey(a)) ?? 0) - (rank.get(fleetKey(b)) ?? 0),
    };
    const order = (a: (typeof all)[number], b: (typeof all)[number]): number => orders[sort.key](a.cluster, b.cluster);
    return {
      counts,
      total: all.length,
      matched: typed.length,
      shown: shown.toSorted((a, b) => (sort.descending ? -order(a, b) : order(a, b))),
    };
  }, [clusters, found, failed, query, show, sort]);

  const silenced = new Set([...(found?.entries() ?? [])].filter(([, h]) => h.silenced !== undefined).map(([k]) => k));

  // The group's own button counts what it shows. A typed filter needs the count said.
  const narrowed = query !== "";
  const result =
    narrowed || rows.shown.length === 0 ? `${String(rows.shown.length)} of ${String(rows.total)} clusters` : "";
  return (
    <>
      <div className="fleet-controls">
        <label className="filter">
          Name, state, node{" "}
          <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} spellCheck={false} />
        </label>
        <fieldset className="segments">
          <legend className="visually-hidden">Show</legend>
          <button type="button" aria-pressed={show === ""} onClick={() => setShow("")}>
            All <span className="count">{rows.matched}</span>
          </button>
          {groups
            .filter((g) => g.group !== "unknown" || (rows.counts.get(g.group) ?? 0) > 0)
            .map((g) => (
              <button key={g.group} type="button" aria-pressed={show === g.group} onClick={() => setShow(g.group)}>
                {groupLabel(g, failed || found !== undefined)}{" "}
                <span className="count">
                  {found === undefined && (g.group === "needs" || g.group === "healthy")
                    ? unknownCount
                    : (rows.counts.get(g.group) ?? 0)}
                </span>
              </button>
            ))}
        </fieldset>
      </div>
      <output className="visually-hidden">{result}</output>
      {rows.shown.length === 0 ? (
        <div className="pad fleet-none">
          <span className="muted">No clusters match</span>
          <button
            type="button"
            onClick={() => {
              setQuery("");
              setShow("");
            }}
          >
            Clear filter
          </button>
        </div>
      ) : (
        <ClusterTable
          cloneable={cloneable}
          found={found}
          rows={rows.shown}
          silenced={silenced}
          query={query}
          sort={sort}
          onSort={setSort}
        />
      )}
      {narrowed && rows.shown.length > 0 && (
        <p className="muted pad fleet-shown">
          {rows.shown.length} of {rows.total}
        </p>
      )}
    </>
  );
}

// A long fleet is drawn a page of rows at a time, the next as the end of the last comes near, so
// the first draw and every read of the fleet after it stay quick however many clusters there are.
const tablePage = 100;

/**
 * scrollerOf is the element that scrolls el up and down, or null for the page itself. One that
 * scrolls only sideways reads as auto both ways, so what counts is content taller than the box.
 */
export function scrollerOf(el: HTMLElement): HTMLElement | null {
  for (let up = el.parentElement; up !== null; up = up.parentElement) {
    if (/auto|scroll/u.test(getComputedStyle(up).overflowY) && up.scrollHeight > up.clientHeight) {
      return up;
    }
  }
  return null;
}

// useTablePages is how many rows to draw, and the element whose coming into view draws more.
function useTablePages(total: number): {
  drawn: number;
  more: () => void;
  end: (el: HTMLElement | null) => () => void;
} {
  const [drawn, setDrawn] = useState(tablePage);
  const more = useCallback(() => setDrawn((n) => n + tablePage), []);
  const end = useCallback(
    (el: HTMLElement | null) => {
      const seen = new IntersectionObserver(
        (entries) => {
          if (entries.some((e) => e.isIntersecting)) {
            more();
          }
        },
        { root: el === null ? null : scrollerOf(el), rootMargin: "600px 0px" },
      );
      if (el !== null) {
        seen.observe(el);
      }
      return () => seen.disconnect();
    },
    [more],
  );
  return { drawn: Math.min(drawn, total), more, end };
}

const rowIntents: ReadonlySet<Intent> = new Set(["scale", "pause", "resume", "backUp", "kubeconfig"]);

function RowActions({
  cluster: c,
  label,
  cloneable,
}: {
  cluster: Cluster;
  label: string;
  cloneable: boolean;
}): JSX.Element | null {
  const actions = clusterActions(c).filter((a) => rowIntents.has(a.intent) && a.blocked === undefined);
  return actions.length === 0 && c.deleting ? null : (
    <RowMenu label={`Actions for ${label}`}>
      {actions.map((a) => (
        <Link key={a.intent} className="button" to={intentPath(c, a.intent)}>
          {a.label}
        </Link>
      ))}
      {!c.deleting &&
        (cloneable ? (
          <Link className="button" to={clonePath(c)}>
            Clone…
          </Link>
        ) : (
          <GateButton reason={createNeeds}>Clone…</GateButton>
        ))}
    </RowMenu>
  );
}

function ClusterTable({
  cloneable,
  found,
  rows,
  silenced,
  query,
  sort,
  onSort,
}: {
  cloneable: boolean;
  found: Map<string, FleetHealth> | undefined;
  rows: { cluster: Cluster; standing: Standing }[];
  silenced: ReadonlySet<string>;
  query: string;
  sort: Sort;
  onSort: (s: Sort) => void;
}): JSX.Element {
  const { drawn, more, end } = useTablePages(rows.length);
  const label = useClusterLabel();
  // Where clusters live in more than one namespace, each row says which.
  const namespaced = new Set(rows.map((r) => r.cluster.namespace)).size > 1;
  const left = rows.length - drawn;
  return (
    <div className="fleet-table">
      <table className="grid">
        <thead>
          <tr>
            <SortHeader label="Cluster" by="name" sort={sort} onSort={onSort} />
            <SortHeader label="Status" by="status" sort={sort} onSort={onSort} />
            <th className="fleet-dist">Distribution</th>
            <SortHeader label="Kubernetes" by="version" sort={sort} onSort={onSort} />
            <th className="number nowrap">Control plane</th>
            <th className="number">Workers</th>
            <th>Use</th>
            <th>Last backup</th>
            <th className="fleet-hosts">Proxmox VE nodes</th>
            <th className="fleet-endpoint">Endpoint</th>
            <SortHeader label="Age" by="age" sort={sort} onSort={onSort} className="fleet-age" />
            <th className="fleet-menu">
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.slice(0, drawn).map(({ cluster: c, standing: s }) => {
            const id = `${c.namespace}/${c.name}`;
            const shown = label(c);
            return (
              <tr key={id}>
                <td className="id fleet-name">
                  <span title={id}>
                    <Link to={clusterPath(c.namespace, c.name)}>{shown}</Link>
                  </span>
                  {namespaced && shown === c.name && <div className="hint">{c.namespace}</div>}
                </td>
                <td className="state fleet-status">
                  <Status state={s.state} text={s.verdict} />
                  {c.paused === true && <Status state="idle" text="Paused" />}
                  {silenced.has(id) && <Status state="idle" text="Silenced" />}
                  {s.group !== "healthy" && s.reason !== s.verdict && (
                    <div className="hint">
                      {/ and \d+ more$/u.test(s.reason) ? (
                        <Link className="pods-note" to={clusterPath(c.namespace, c.name, s.view)}>
                          {s.reason}
                        </Link>
                      ) : (
                        s.reason
                      )}
                    </div>
                  )}
                  <PodsNote cluster={c} />
                  {hasKeptPlan(c) && <div className="staged-value">Changes in the plan</div>}
                  <PendingDeletions cluster={id} />
                </td>
                <td className="nowrap fleet-dist">
                  {distributionName(c.distribution)}
                  {c.talos && <div className="hint">Talos {c.talos.version}</div>}
                </td>
                <td className="nowrap fleet-version">
                  <span className="id">{shownVersion(c)}</span>
                  <div className="hint fleet-dist-fold">{distributionName(c.distribution)}</div>
                </td>
                <td className="number" data-label="Control plane">
                  {c.controlPlane.ready}/{c.controlPlane.desired}
                </td>
                <td className="number" data-label="Workers">
                  {c.workers.ready}/{c.workers.desired}
                </td>
                <td className="nowrap fleet-use">
                  <Use usage={c.usage} />
                </td>
                <td className="nowrap fleet-backup" data-label="Last backup">
                  {lastBackup(c, found?.get(id))}
                </td>
                <td className="fleet-hosts" title={hostsOf(c).join(", ")}>
                  <Hosts hosts={hostsOf(c)} query={query} />
                </td>
                <td className="id nowrap fleet-endpoint">{c.endpoint ?? ""}</td>
                <td
                  className="nowrap fleet-age"
                  title={`${dateTime(c.created)}${filled(c.createdBy) ? ` by ${c.createdBy}` : ""}`}
                >
                  {age(c.created)}
                </td>
                <td className="fleet-menu">
                  <RowActions cluster={c} label={shown} cloneable={cloneable} />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {left > 0 && (
        <div className="fleet-more" ref={end} key={drawn}>
          <button type="button" onClick={more}>
            Show {Math.min(left, tablePage)} more
          </button>
        </div>
      )}
    </div>
  );
}
