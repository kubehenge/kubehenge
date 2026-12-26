import {
  useEffect,
  useEffectEvent,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type JSX,
  type KeyboardEvent,
} from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { giveFocusBack } from "./focus";
import { navigate } from "./router";
import { shortcutsOn } from "./shortcut-setting";
import type { Cluster, Machine, Versions } from "./types";
import { Dialog } from "./ui";
import { noUpgrade, versionsAsked } from "./upgrade-offer";

// The clusters last visited, which search opens on.
const recentKey = "kubehenge-recent-clusters";
const recentKept = 3;

function readRecent(): string[] {
  try {
    const kept: unknown = JSON.parse(localStorage.getItem(recentKey) ?? "[]");
    return Array.isArray(kept) ? kept.filter((k): k is string => typeof k === "string") : [];
  } catch {
    return [];
  }
}

function useKeepRecent(open: string | undefined): void {
  useEffect(() => {
    if (open === undefined) {
      return;
    }
    try {
      localStorage.setItem(
        recentKey,
        JSON.stringify([open, ...readRecent().filter((k) => k !== open)].slice(0, recentKept + 1)),
      );
    } catch {
      // A browser that keeps nothing still searches.
    }
  }, [open]);
}

const versionsKey = (c: Cluster): string => {
  const { distribution, os } = versionsAsked(c);
  return `${distribution}/${os ?? ""}`;
};

// useOfferedVersions reads, while search is open, what each cluster may be upgraded to, so that search
// offers an upgrade only where the cluster's header does.
function useOfferedVersions(wanted: boolean, clusters: Cluster[]): ReadonlyMap<string, Versions> {
  const [offered, setOffered] = useState<ReadonlyMap<string, Versions>>(new Map());
  const asked = wanted ? [...new Set(clusters.map((c) => versionsKey(c)))].toSorted().join(" ") : "";
  useEffect(() => {
    for (const key of asked.split(" ").filter((k) => k !== "")) {
      const [distribution = "", os = ""] = key.split("/");
      void (async () => {
        try {
          const read = await api.versions(distribution, os === "" ? undefined : os);
          setOffered((m) => new Map(m).set(key, read));
        } catch {
          // Unread, the upgrade stays offered and its dialog says why it cannot.
        }
      })();
    }
  }, [asked]);
  return offered;
}

// How many clusters search reads at once.
const readsAtOnce = 4;

// useMachines reads, while search is open, each cluster's machines, which the fleet list leaves out.
// The server gives each user only the clusters and VMs they may see.
function useMachines(wanted: boolean, clusters: Cluster[]): ReadonlyMap<string, Machine[]> {
  const [read, setRead] = useState<ReadonlyMap<string, Machine[]>>(new Map());
  const asked = wanted
    ? clusters
        .map((c) => `${c.namespace}/${c.name}`)
        .toSorted()
        .join(" ")
    : "";
  useEffect(() => {
    const closed = new AbortController();
    const queue = asked.split(" ").filter((k) => k !== "");
    const readNext = async (): Promise<void> => {
      const key = queue.shift();
      if (key === undefined || closed.signal.aborted) {
        return;
      }
      const [namespace = "", name = ""] = key.split("/");
      try {
        const { machines = [] } = await api.cluster(namespace, name, closed.signal);
        setRead((m) => new Map(m).set(key, machines));
      } catch {
        // Unread, its machines are not found and the rest of search works.
      }
      await readNext();
    };
    for (let i = 0; i < readsAtOnce; i++) {
      void readNext();
    }
    return () => closed.abort();
  }, [asked]);
  return read;
}

// places are the machines and the Proxmox VE nodes search finds, each leading to a cluster's machines.
function places(clusters: Cluster[], machines: ReadonlyMap<string, Machine[]>): Command[] {
  return clusters.flatMap((c) => {
    const key = `${c.namespace}/${c.name}`;
    const path = clusterPath(c.namespace, c.name, "machines");
    return [
      ...(machines.get(key) ?? []).map((m) => ({
        id: `machine-${key}/${m.name}`,
        label: m.name,
        kind: "Machine",
        words: [m.vmid, ...(m.addresses ?? [])].join(" "),
        sought: true,
        run: () => navigate(`${path}?machine=${encodeURIComponent(m.name)}`),
      })),
      ...(c.hosts ?? []).map((node) => ({
        id: `node-${key}/${node}`,
        label: `${node}: ${c.name} machines`,
        kind: "Proxmox VE node",
        sought: true,
        run: () => navigate(path),
      })),
    ];
  });
}

/** upgradeRefused says why a cluster cannot be upgraded: it is paused, or has no version to go to. */
export const upgradeRefused = (c: Cluster, offered: ReadonlyMap<string, Versions>): string | undefined =>
  c.paused === true ? "Paused" : noUpgrade(c, offered.get(versionsKey(c)))?.why;

/** What search starts from: the clusters it opens on, and what each may be upgraded to. */
export interface SearchStart {
  opening: string[];
  offered: ReadonlyMap<string, Versions>;
  places: Command[];
}

/** useSearchStart puts the clusters that need the reader first, then those last visited, without the one open. */
export function useSearchStart(
  stands: readonly { cluster: Cluster; standing: { group: string } }[],
  here: { namespace: string; name: string } | undefined,
  searching: boolean,
): SearchStart {
  const open = here === undefined ? undefined : `${here.namespace}/${here.name}`;
  useKeepRecent(open);
  const clusters = stands.map((r) => r.cluster);
  const offered = useOfferedVersions(searching, clusters);
  const machines = useMachines(searching, clusters);
  const needing = stands
    .filter((r) => r.standing.group === "needs")
    .map((r) => `${r.cluster.namespace}/${r.cluster.name}`);
  const opening = [...new Set([...needing, ...(searching ? readRecent() : [])])].filter((key) => key !== open);
  return { opening, offered, places: searching ? places(clusters, machines) : [] };
}

/** Something the palette can do: go to a page, or start an action. */
export interface Command {
  id: string;
  label: string;
  /** What kind of thing it is, shown beside it: a cluster, a view, a page. */
  kind: string;
  /** The key that does it outside the palette, when there is one. */
  keys?: string;
  /** Further words it is found by. */
  words?: string;
  /** Why it cannot start now. It stays listed, off, with the reason. */
  blocked?: string | undefined;
  /** Where it stands among those listed first before anything is typed. */
  opens?: number | undefined;
  /** Listed only once something is typed. */
  sought?: boolean;
  run: () => void;
}

// The palette shows this many matches. The rest are a few more letters away.
const shownMatches = 12;

// What a typed word counts for: the start of a word in the text, or inside one. A whole text
// that is what was typed counts most.
const wordStartScore = 3;
const insideScore = 1;
const exactScore = 10;

// score says how well a query matches a text, every typed word found in it whole, or -1 when one
// is not.
export function score(query: string, text: string): number {
  const words = query
    .toLowerCase()
    .split(/\s+/u)
    .filter((w) => w !== "");
  if (words.length === 0) {
    return 0;
  }
  const t = text.toLowerCase();
  let total = t.trim() === words.join(" ") ? exactScore : 0;
  for (const w of words) {
    let found = t.indexOf(w);
    if (found === -1) {
      return -1;
    }
    let start = false;
    while (found !== -1 && !start) {
      start = found === 0 || /[\s/:.-]/u.test(t[found - 1] ?? "");
      found = start ? found : t.indexOf(w, found + 1);
    }
    total += start ? wordStartScore : insideScore;
  }
  return total;
}

// Of equal matches, a cluster comes first, since a name most often means going there, then what one
// can do, then the rest.
const kindOrder: Readonly<Record<string, number>> = { Cluster: 0, Action: 1 };
const doesFirst = (c: Command): number => kindOrder[c.kind] ?? 2;

const isBlocked = (c: Command): number => (c.blocked === undefined ? 0 : 1);

// Without a query the list opens on those marked for it, then on the other clusters.
const opensAt = (c: Command): number =>
  c.opens ?? (c.kind === "Cluster" ? Number.MAX_SAFE_INTEGER - 1 : Number.MAX_SAFE_INTEGER);

// Without a query, blocked entries stay listed after those that can run. With one, rank decides and
// the open cluster's entries come first among equals, so a blocked one is never passed over for the
// same action of another cluster.
function matches(commands: Command[], query: string): Command[] {
  if (query.trim() === "") {
    return commands
      .filter((c) => c.sought !== true)
      .toSorted((a, b) => isBlocked(a) - isBlocked(b) || opensAt(a) - opensAt(b));
  }
  return commands
    .map((c) => ({ c, s: score(query, `${c.label} ${c.words ?? ""}`) }))
    .filter((m) => m.s >= 0)
    .toSorted((a, b) => b.s - a.s || doesFirst(a.c) - doesFirst(b.c))
    .map((m) => m.c);
}

/** Palette finds any page, cluster or action by a few letters of its name. */
export function Palette({ commands, onClose }: { commands: Command[]; onClose: () => void }): JSX.Element {
  const ref = useRef<HTMLDialogElement>(null);
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const listId = useId();
  const found = matches(commands, query);
  const shown = found.slice(0, shownMatches);
  const chosen = shown[Math.min(active, shown.length - 1)];

  // The list scrolls, so the highlighted option is kept in view as the arrow keys move it.
  const chosenId = chosen === undefined ? undefined : `${listId}-${chosen.id}`;
  useEffect(() => {
    if (chosenId !== undefined) {
      document.querySelector(`#${CSS.escape(chosenId)}`)?.scrollIntoView({ block: "nearest" });
    }
  }, [chosenId]);

  useLayoutEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const d = ref.current;
    if (d && !d.open) {
      d.showModal();
      d.querySelector("input")?.focus();
    }
    // A command that leads to another page moves the focus there itself, after this.
    return () => giveFocusBack(opener, d);
  }, []);

  const run = (c: Command | undefined): void => {
    if (c === undefined || c.blocked !== undefined) {
      return;
    }
    onClose();
    c.run();
  };

  const onKey = (e: KeyboardEvent<HTMLInputElement>): void => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActive((a) => (shown.length === 0 ? 0 : (Math.min(a, shown.length - 1) + 1) % shown.length));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActive((a) => (shown.length === 0 ? 0 : (Math.min(a, shown.length - 1) - 1 + shown.length) % shown.length));
    } else if (e.key === "Enter") {
      e.preventDefault();
      run(chosen);
    }
  };

  return (
    <dialog
      ref={ref}
      className="palette"
      aria-label="Go to or run"
      closedby="any"
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
    >
      <input
        type="text"
        role="combobox"
        aria-label="Go to or run"
        aria-expanded="true"
        aria-controls={listId}
        aria-activedescendant={chosen ? `${listId}-${chosen.id}` : undefined}
        placeholder="Go to or run…"
        autoComplete="off"
        spellCheck={false}
        value={query}
        onChange={(e) => {
          setQuery(e.target.value);
          setActive(0);
        }}
        onKeyDown={onKey}
      />
      {/* oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- a list that filters as one types, which no select does */}
      <div id={listId} role="listbox" aria-label="Matches" className="palette-list">
        {shown.map((c) => (
          <div
            key={c.id}
            id={`${listId}-${c.id}`}
            // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- an option of that list
            role="option"
            tabIndex={-1}
            aria-selected={c === chosen}
            aria-disabled={c.blocked === undefined ? undefined : true}
            className="palette-option"
            onMouseMove={() => setActive(shown.indexOf(c))}
            onClick={() => run(c)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                run(c);
              }
            }}
          >
            <span className="palette-label">{c.label}</span>
            {c.blocked !== undefined && <span className="palette-reason">{c.blocked}</span>}
            <span className="palette-kind">{c.kind}</span>
            {c.keys !== undefined && (
              <span className="palette-keys" aria-hidden="true">
                <Keys keys={c.keys} />
              </span>
            )}
          </div>
        ))}
      </div>
      <output className={shown.length === 0 ? "palette-none" : "visually-hidden"}>
        {shown.length === 0 ? "No matches" : `${String(found.length)} ${found.length === 1 ? "match" : "matches"}`}
      </output>
      {found.length > shown.length && (
        <p className="palette-none">{found.length - shown.length} more. Type to narrow the list</p>
      )}
    </dialog>
  );
}

// Keys shows a key, or a sequence of keys pressed one after the other, as keycaps: a letter as its
// key is labelled.
function Keys({ keys }: { keys: string }): JSX.Element {
  return (
    <>
      {keys.split(" ").map((k, i) => (
        <kbd key={`${String(i)}-${k}`}>{k.toUpperCase()}</kbd>
      ))}
    </>
  );
}

/** A key, or a sequence of two ("g c"), that does something anywhere on the page, outside fields and dialogs. */
export interface Shortcut {
  keys: string;
  what: string;
  /** Whether the key is for this page. A key for another page does nothing here. */
  on?: boolean;
  run: () => void;
}

// typing tells whether a key goes into a field, where it is the user's text, not a command.
function typing(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) {
    return false;
  }
  return target.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName);
}

// The second key of a sequence such as "g c" counts only this soon after the first.
const sequenceWait = 1500;

/**
 * useShortcuts runs the page's keys: Ctrl K (or ⌘ K) opens the palette from anywhere, the others
 * only where nothing else takes them, outside fields and with no dialog open, and not when switched off. Keys that leave the
 * page or change its layout are two-key sequences ("g c"), so a stray key does neither.
 */
export function useShortcuts(openPalette: () => void, shortcuts: Shortcut[]): void {
  const pending = useRef<{ key: string; at: number }>(undefined);
  const onKey = useEffectEvent((e: globalThis.KeyboardEvent) => {
    if (e.key.toLowerCase() === "k" && (e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey) {
      // A dialog holds its entries, so the key is left to the browser there.
      if (document.querySelector("dialog[open]") === null) {
        e.preventDefault();
        openPalette();
      }
      return;
    }
    if (!shortcutsOn() || e.ctrlKey || e.metaKey || e.altKey || e.defaultPrevented || typing(e.target)) {
      return;
    }
    if (document.querySelector("dialog[open]") !== null) {
      return;
    }
    const live = shortcuts.filter((x) => x.on !== false);
    const first = pending.current;
    pending.current = undefined;
    const now = performance.now();
    const sequence = first !== undefined && now - first.at < sequenceWait ? `${first.key} ${e.key}` : undefined;
    const s = live.find((x) => x.keys === sequence) ?? live.find((x) => x.keys === e.key);
    if (s) {
      e.preventDefault();
      s.run();
      return;
    }
    if (live.some((x) => x.keys.startsWith(`${e.key} `))) {
      e.preventDefault();
      pending.current = { key: e.key, at: now };
    }
  });
  // Before the browser paints, so a key pressed as soon as the bar shows is not lost.
  useLayoutEffect(() => {
    const listener = (e: globalThis.KeyboardEvent): void => onKey(e);
    window.addEventListener("keydown", listener);
    return () => window.removeEventListener("keydown", listener);
  }, []);
}

/** ShortcutsDialog lists the keys the page answers to. */
export function ShortcutsDialog({ shortcuts, onClose }: { shortcuts: Shortcut[]; onClose: () => void }): JSX.Element {
  return (
    <Dialog
      title="Keyboard shortcuts"
      onClose={onClose}
      actions={
        <button type="button" className="primary" onClick={onClose}>
          Done
        </button>
      }
    >
      <table className="grid keys">
        <tbody>
          <tr>
            <th scope="row">
              <kbd>Ctrl</kbd> <kbd>K</kbd>
            </th>
            <td>Go to or run</td>
          </tr>
          {shortcuts.map((s) => (
            <tr key={s.keys} className={s.on === false ? "muted" : undefined}>
              <th scope="row">
                <Keys keys={s.keys} />
              </th>
              <td>{s.on === false ? `${s.what}, on a cluster` : s.what}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Dialog>
  );
}
