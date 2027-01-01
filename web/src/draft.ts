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
      const touched = Object.keys(draft.typed);
      setDraft({ opened: only(newest, touched), typed: only(merged, touched), theirs: only(newest, clashes) });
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
