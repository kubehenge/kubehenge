import { useState } from "react";

type Fields = Record<string, unknown>;

const workedOut = new Set(["controllerImageRelease", "siteBundle", "bundle", "publicIssuer"]);

const isFields = (v: unknown): v is Fields => typeof v === "object" && v !== null && !Array.isArray(v);

const canonical = (v: unknown): string | undefined =>
  JSON.stringify(v, (key, x: unknown) => {
    const kept = isFields(x) ? Object.fromEntries(Object.entries(x).toSorted(([a], [b]) => a.localeCompare(b))) : x;
    return workedOut.has(key) ? undefined : kept;
  });

export const sameValue = (a: unknown, b: unknown): boolean => canonical(a) === canonical(b);

function countedAsOne(saved: Fields, keys: Set<string>): string[][] {
  const families = saved["ipFamilies"];
  const gateway = Array.isArray(families) && families[0] === "IPv6" ? "gatewayIPv6" : "gateway";
  const together = [
    ["nodes", "nodeAddresses", "nodeAddressesIPv6"],
    ["apiAddress", gateway],
  ];
  const grouped = new Set(together.flat());
  return [...together, ...[...keys].filter((k) => !grouped.has(k)).map((k) => [k])];
}

const field = (v: unknown, key: string): unknown => (isFields(v) ? v[key] : undefined);

function taking(to: Fields, from: unknown, key: string): Fields {
  const out = { ...to };
  const value = field(from, key);
  if (value === undefined) {
    delete out[key];
  } else {
    out[key] = value;
  }
  return out;
}

function providerOf(typed: unknown, saved: unknown[]): unknown {
  const was = saved.find((k) => field(k, "issuerURL") === field(typed, "issuerURL"));
  return isFields(typed) ? taking(typed, was, "publicIssuer") : typed;
}

function takeWorkedOut(merged: Fields, saved: Fields): Fields {
  const release = taking(merged, saved, "controllerImageRelease");
  const out = taking(release, release["siteCA"] === saved["siteCA"] ? saved : undefined, "siteBundle");
  const { proxy, clusterOIDC } = out;
  if (isFields(proxy) && proxy["caBundle"] === field(saved["proxy"], "caBundle")) {
    out["proxy"] = taking(proxy, saved["proxy"], "bundle");
  }
  const known = saved["clusterOIDC"];
  if (Array.isArray(clusterOIDC) && Array.isArray(known)) {
    out["clusterOIDC"] = clusterOIDC.map((p: unknown) => providerOf(p, known));
  }
  return out;
}

export function rebase<T extends object>(opened: T, typed: T, saved: T): { merged: T; clashes: string[] } {
  const o: Fields = Object.fromEntries(Object.entries(opened));
  const y: Fields = Object.fromEntries(Object.entries(typed));
  const s: Fields = Object.fromEntries(Object.entries(saved));
  const merged: Fields = { ...y };
  const clashes: string[] = [];
  const keys = new Set([...Object.keys(o), ...Object.keys(y), ...Object.keys(s)]);
  for (const fields of countedAsOne(s, keys)) {
    const same = (a: Fields, b: Fields): boolean => fields.every((f) => sameValue(a[f], b[f]));
    const theyChanged = !same(o, s);
    if (theyChanged && same(o, y)) {
      for (const f of fields) {
        merged[f] = s[f];
      }
    } else if (theyChanged) {
      clashes.push(...fields.filter((f) => !sameValue(y[f], s[f])));
    }
  }
  const present = Object.fromEntries(Object.entries(takeWorkedOut(merged, s)).filter(([, v]) => v !== undefined));
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- every field comes from one of three values of T
  return { merged: present as T, clashes: clashes.toSorted() };
}

export interface EntryClash<T> {
  key: string;
  theirs: T | undefined;
  change: "added" | "changed" | "removed";
}

function inOrder<T>(keys: Map<string, T>, first: string[], then: string[]): T[] {
  const order = [...first];
  for (const [at, key] of then.entries()) {
    if (!order.includes(key)) {
      order.splice(at, 0, key);
    }
  }
  return order.flatMap((key) => {
    const entry = keys.get(key);
    return entry === undefined ? [] : [entry];
  });
}

const byKey = <T>(list: T[], keyOf: (entry: T) => string): Map<string, T> =>
  new Map(list.map((entry) => [keyOf(entry), entry]));

export function rebaseList<T extends object>(
  { opened, typed, saved }: { opened: T[]; typed: T[]; saved: T[] },
  keyOf: (entry: T) => string,
): { merged: T[]; clashes: EntryClash<T>[] } {
  const o = byKey(opened, keyOf);
  const y = byKey(typed, keyOf);
  const s = byKey(saved, keyOf);
  const kept = new Map<string, T>();
  const clashes: EntryClash<T>[] = [];
  for (const key of new Set([...o.keys(), ...y.keys(), ...s.keys()])) {
    const theirs = s.get(key);
    const mine = y.get(key);
    const theyChanged = !sameValue(o.get(key), theirs);
    const entry = theyChanged && sameValue(o.get(key), mine) ? theirs : mine;
    if (entry !== undefined) {
      const copy = Object.fromEntries(Object.entries(entry));
      // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- an entry of T with its own worked-out mark
      kept.set(key, taking(copy, theirs, "publicIssuer") as T);
    }
    if (theyChanged && !sameValue(entry, theirs)) {
      const added = o.has(key) ? "changed" : "added";
      clashes.push({ key, theirs, change: theirs === undefined ? "removed" : added });
    }
  }
  const shared = (keys: Map<string, T>, other: Map<string, T>): string[] =>
    [...keys.keys()].filter((k) => other.has(k));
  const typedOrder = [...y.keys()];
  const savedOrder = [...s.keys()];
  const merged = sameValue(shared(o, s), shared(s, o))
    ? inOrder(kept, typedOrder, savedOrder)
    : inOrder(kept, savedOrder, typedOrder);
  return { merged, clashes };
}

export function useListDraft<T extends object>({
  saved,
  held,
  clean,
  keyOf,
}: {
  saved: T[];
  held: boolean;
  clean: (list: T[]) => T[];
  keyOf: (entry: T) => string;
}): {
  list: T[];
  shown: number;
  initial: T[];
  unchanged: boolean;
  clashes: EntryClash<T>[];
  set: (list: T[]) => void;
  check: (newest: T[]) => T[] | undefined;
  takeTheirs: (clash: EntryClash<T>) => void;
  sent: () => void;
} {
  const [draft, setDraft] = useState(() => ({
    seen: saved,
    base: saved,
    list: saved,
    initial: saved,
    shown: 0,
    clashes: [] as EntryClash<T>[],
  }));
  const same = (a: T[], b: T[]): boolean => sameValue(clean(a), clean(b));
  if (!held && !same(draft.seen, saved) && same(draft.list, draft.base)) {
    setDraft((d) => ({ seen: saved, base: saved, list: saved, initial: saved, shown: d.shown + 1, clashes: [] }));
  }
  const entries = byKey(clean(draft.list), keyOf);
  return {
    list: draft.list,
    shown: draft.shown,
    initial: draft.initial,
    unchanged: same(draft.list, draft.base),
    clashes: draft.clashes.filter((c) => !sameValue(entries.get(c.key), c.theirs)),
    set: (list) => setDraft((d) => ({ ...d, list })),
    check: (newest) => {
      const { merged, clashes } = rebaseList(
        { opened: clean(draft.base), typed: clean(draft.list), saved: clean(newest) },
        keyOf,
      );
      if (clashes.length > 0) {
        setDraft((d) => ({ ...d, base: newest, list: merged, initial: merged, shown: d.shown + 1, clashes }));
      }
      return clashes.length === 0 ? merged : undefined;
    },
    takeTheirs: ({ key, theirs }) =>
      setDraft((d) => {
        const at = d.list.findIndex((entry) => keyOf(entry) === key);
        const list = d.list.filter((entry) => keyOf(entry) !== key);
        if (theirs !== undefined) {
          list.splice(at === -1 ? list.length : at, 0, theirs);
        }
        return { ...d, list, initial: list, shown: d.shown + 1, clashes: d.clashes.filter((c) => c.key !== key) };
      }),
    sent: () => setDraft((d) => ({ ...d, base: d.list, clashes: [] })),
  };
}

interface Typed<T> {
  opened: Partial<T>;
  typed: Partial<T>;
  theirs: Partial<T>;
}

const untouched = <T>(): Typed<T> => ({ opened: {}, typed: {}, theirs: {} });

const only = <T extends object>(from: T, keys: string[]): Partial<T> =>
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- a subset of T's own entries
  Object.fromEntries(Object.entries(from).filter(([k]) => keys.includes(k))) as Partial<T>;

export interface Draft<T> {
  values: T;
  theirs: Partial<T>;
  set: (patch: Partial<T>, shown?: T) => void;
  check: (newest: T) => T | undefined;
  takeTheirs: (key: keyof T) => void;
  reset: () => void;
}

const asTyped = <T>(values: T): T => values;

export function useDraft<T extends object>(saved: T, clean: (values: T) => T = asTyped): Draft<T> {
  const [draft, setDraft] = useState<Typed<T>>(untouched);
  const values: T = { ...saved, ...draft.typed };
  return {
    values,
    theirs: draft.theirs,
    set: (patch, shown = saved) =>
      setDraft((d) => ({
        ...d,
        opened: { ...only(shown, Object.keys(patch)), ...d.opened },
        typed: { ...d.typed, ...patch },
      })),
    check: (newest) => {
      const { merged, clashes } = rebase(clean({ ...saved, ...draft.opened }), clean(values), clean(newest));
      if (clashes.length > 0) {
        const touched = Object.keys(draft.typed);
        setDraft({ opened: only(newest, touched), typed: only(merged, touched), theirs: only(newest, clashes) });
      }
      return clashes.length === 0 ? merged : undefined;
    },
    takeTheirs: (key) =>
      setDraft((d) => {
        const theirs = { ...d.theirs };
        delete theirs[key];
        return { ...d, typed: { ...d.typed, [key]: d.theirs[key] }, theirs };
      }),
    reset: () => setDraft(untouched),
  };
}
