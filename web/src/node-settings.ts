import type { NodesVariable } from "./types";
import { oneOf, record, records, text } from "./values";

export const taintEffects = ["NoSchedule", "PreferNoSchedule", "NoExecute"] as const;
export type TaintEffect = (typeof taintEffects)[number];

export interface NodeLabel {
  key: string;
  value: string;
}

export interface NodeTaint {
  key: string;
  value: string;
  effect: string;
}

export interface NodeSettings {
  labels: NodeLabel[];
  taints: NodeTaint[];
}

export const noNodeSettings: NodeSettings = { labels: [], taints: [] };

export const maxLabels = 50;
export const maxTaints = 20;

const maxPart = 63;
const maxPrefix = 253;

const namePattern = /^[A-Za-z0-9](?:[-A-Za-z0-9_.]*[A-Za-z0-9])?$/u;
const prefixPattern = /^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?(?:\.[a-z0-9](?:[-a-z0-9]*[a-z0-9])?)*$/u;

// The keys under kubernetes.io that the kubelet lets a node carry.
const kubeletKeys = new Set([
  "kubernetes.io/hostname",
  "kubernetes.io/os",
  "kubernetes.io/arch",
  "beta.kubernetes.io/os",
  "beta.kubernetes.io/arch",
  "beta.kubernetes.io/instance-type",
  "node.kubernetes.io/instance-type",
  "topology.kubernetes.io/zone",
  "topology.kubernetes.io/region",
  "failure-domain.beta.kubernetes.io/zone",
  "failure-domain.beta.kubernetes.io/region",
]);

const reservedDomains = ["kubernetes.io", "k8s.io"];
const kubeletDomains = ["kubelet.kubernetes.io", "node.kubernetes.io"];

const within = (prefix: string, domains: string[]): boolean =>
  domains.some((d) => prefix === d || prefix.endsWith(`.${d}`));

const nameRule = "Letters, digits, dashes, dots and underscores, from a letter or digit";

export function keyProblem(key: string): string | undefined {
  if (key === "") {
    return "Enter a key";
  }
  const parts = key.split("/");
  const name = parts.at(-1) ?? "";
  const prefix = parts.length === 2 ? parts[0] : undefined;
  if (parts.length > 2) {
    return "Use name or prefix/name";
  }
  if (prefix !== undefined && (prefix.length > maxPrefix || !prefixPattern.test(prefix))) {
    return "The prefix is a DNS name of at most 253 characters";
  }
  if (name.length > maxPart) {
    return `The name is at most ${maxPart} characters`;
  }
  return namePattern.test(name) ? undefined : nameRule;
}

export function valueProblem(value: string): string | undefined {
  if (value === "") {
    return undefined;
  }
  if (value.length > maxPart) {
    return `At most ${maxPart} characters`;
  }
  return namePattern.test(value) ? undefined : nameRule;
}

export function reservedProblem(key: string): string | undefined {
  const [prefix, name] = key.split("/");
  if (name === undefined || prefix === undefined || !within(prefix, reservedDomains)) {
    return undefined;
  }
  if (kubeletKeys.has(key) || within(prefix, kubeletDomains)) {
    return undefined;
  }
  return "The kubelet refuses labels in kubernetes.io and k8s.io, except kubelet.kubernetes.io/ and node.kubernetes.io/.";
}

export interface RowProblem {
  key?: string;
  value?: string;
  effect?: string;
}

const duplicate = "Each key once per pool.";

const blankRow = (r: { key: string; value: string }): boolean => r.key.trim() === "" && r.value === "";

const withoutBlanks = (s: NodeSettings): NodeSettings => ({
  labels: s.labels.filter((l) => !blankRow(l)),
  taints: s.taints.filter((t) => !blankRow(t)),
});

function repeated(keys: string[]): boolean[] {
  return keys.map((k, i) => k !== "" && keys.indexOf(k) !== i);
}

export function labelProblems(labels: NodeLabel[]): RowProblem[] {
  const again = repeated(labels.map((l) => l.key));
  return labels.map((l, i) => {
    if (blankRow(l)) {
      return {};
    }
    const key = keyProblem(l.key) ?? reservedProblem(l.key) ?? (again[i] === true ? duplicate : undefined);
    const value = valueProblem(l.value);
    return { ...(key !== undefined && { key }), ...(value !== undefined && { value }) };
  });
}

export function taintProblems(taints: NodeTaint[]): RowProblem[] {
  const again = repeated(taints.map((t) => t.key));
  return taints.map((t, i) => {
    if (blankRow(t)) {
      return {};
    }
    const key = keyProblem(t.key) ?? (again[i] === true ? duplicate : undefined);
    const value = valueProblem(t.value);
    const effect = oneOf(taintEffects, t.effect) ? undefined : `Choose ${taintEffects.join(", ")}`;
    return {
      ...(key !== undefined && { key }),
      ...(value !== undefined && { value }),
      ...(effect !== undefined && { effect }),
    };
  });
}

const firstOf = (rows: RowProblem[]): string | undefined =>
  rows.map((r) => r.key ?? r.value ?? r.effect).find((p) => p !== undefined);

export function nodeSettingsProblem(s: NodeSettings): string | undefined {
  const set = withoutBlanks(s);
  if (set.labels.length > maxLabels) {
    return `At most ${maxLabels} labels`;
  }
  if (set.taints.length > maxTaints) {
    return `At most ${maxTaints} taints`;
  }
  return firstOf(labelProblems(s.labels)) ?? firstOf(taintProblems(s.taints));
}

export function nodesOf(v: unknown): NodeSettings {
  const r = record(v);
  return {
    labels: records(r["labels"]).map((l) => ({ key: text(l["key"]) ?? "", value: text(l["value"]) ?? "" })),
    taints: records(r["taints"]).map((t) => ({
      key: text(t["key"]) ?? "",
      value: text(t["value"]) ?? "",
      effect: text(t["effect"]) ?? "NoSchedule",
    })),
  };
}

const taintVariable = (t: NodeTaint): NodesVariable["taints"][number] => ({
  key: t.key,
  ...(t.value !== "" && { value: t.value }),
  effect: t.effect,
});

export function nodesVariable(all: NodeSettings): NodesVariable {
  const s = withoutBlanks(all);
  return {
    labels: s.labels.map((l) => ({ key: l.key, value: l.value })),
    taints: s.taints.map(taintVariable),
  };
}

export const hasBlankRow = (s: NodeSettings): boolean => s.labels.some(blankRow) || s.taints.some(blankRow);

export const hasNodeSettings = (all: NodeSettings): boolean => {
  const s = withoutBlanks(all);
  return s.labels.length > 0 || s.taints.length > 0;
};

export const sameNodeSettings = (a: NodeSettings, b: NodeSettings): boolean =>
  JSON.stringify(nodesVariable(a)) === JSON.stringify(nodesVariable(b));

export const labelText = (l: NodeLabel): string => `${l.key}=${l.value}`;

export const taintText = (t: NodeTaint): string => `${t.key}${t.value === "" ? "" : `=${t.value}`}:${t.effect}`;

export function nodeSettingsText(all: NodeSettings): string {
  const s = withoutBlanks(all);
  const parts: string[] = [];
  if (s.labels.length > 0) {
    parts.push(`${s.labels.length} ${s.labels.length === 1 ? "label" : "labels"}`);
  }
  if (s.taints.length > 0) {
    parts.push(`${s.taints.length} ${s.taints.length === 1 ? "taint" : "taints"}`);
  }
  return parts.length > 0 ? parts.join(", ") : "None";
}
