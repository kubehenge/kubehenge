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

import { giveFocusBack } from "./focus";
import { shortcutsOn } from "./shortcut-setting";
import { Dialog } from "./ui";

export interface Command {
  id: string;
  label: string;
  kind: string;
  keys?: string;
  words?: string;
  blocked?: string | undefined;
  run: () => void;
}

const shownMatches = 12;

const wordStartScore = 3;
const insideScore = 1;
const exactScore = 10;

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

const kindOrder: Readonly<Record<string, number>> = { Cluster: 0, Action: 1 };
const doesFirst = (c: Command): number => kindOrder[c.kind] ?? 2;

const isBlocked = (c: Command): number => (c.blocked === undefined ? 0 : 1);

function matches(commands: Command[], query: string): Command[] {
  if (query.trim() === "") {
    return commands.toSorted((a, b) => isBlocked(a) - isBlocked(b));
  }
  return commands
    .map((c) => ({ c, s: score(query, `${c.label} ${c.words ?? ""}`) }))
    .filter((m) => m.s >= 0)
    .toSorted((a, b) => b.s - a.s || doesFirst(a.c) - doesFirst(b.c))
    .map((m) => m.c);
}

export function Palette({ commands, onClose }: { commands: Command[]; onClose: () => void }): JSX.Element {
  const ref = useRef<HTMLDialogElement>(null);
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const listId = useId();
  const found = matches(commands, query);
  const shown = found.slice(0, shownMatches);
  const chosen = shown[Math.min(active, shown.length - 1)];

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

function Keys({ keys }: { keys: string }): JSX.Element {
  return (
    <>
      {keys.split(" ").map((k, i) => (
        <kbd key={`${String(i)}-${k}`}>{k.toUpperCase()}</kbd>
      ))}
    </>
  );
}

export interface Shortcut {
  keys: string;
  what: string;
  on?: boolean;
  run: () => void;
}

function typing(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) {
    return false;
  }
  return target.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName);
}

const sequenceWait = 1500;

export function useShortcuts(openPalette: () => void, shortcuts: Shortcut[]): void {
  const pending = useRef<{ key: string; at: number }>(undefined);
  const onKey = useEffectEvent((e: globalThis.KeyboardEvent) => {
    if (e.key.toLowerCase() === "k" && (e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey) {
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
  useLayoutEffect(() => {
    const listener = (e: globalThis.KeyboardEvent): void => onKey(e);
    window.addEventListener("keydown", listener);
    return () => window.removeEventListener("keydown", listener);
  }, []);
}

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
