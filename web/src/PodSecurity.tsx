import type { JSX } from "react";

import type { ClusterClass } from "./types";
import { Field, useClasses } from "./ui";
import { oneOf, record, text } from "./values";

/** The Pod Security Standard levels Pod Security Admission enforces. Privileged is the classes' default. */
export const admissionLevels = ["privileged", "baseline", "restricted"] as const;
export type AdmissionLevel = (typeof admissionLevels)[number];

/** The levels Kyverno's policies enforce. Off leaves Kyverno out of the cluster. */
export const kyvernoLevels = ["off", "baseline", "restricted"] as const;
export type KyvernoLevel = (typeof kyvernoLevels)[number];

export interface PodSecurity {
  admission: AdmissionLevel;
  kyverno: KyvernoLevel;
}

const levelNames: Record<AdmissionLevel | KyvernoLevel, string> = {
  off: "Off",
  privileged: "Privileged",
  baseline: "Baseline",
  restricted: "Restricted",
};

/** admissionDefault is the level a class gives a cluster that names none. */
export function admissionDefault(c: ClusterClass | undefined): AdmissionLevel {
  const d = text(c?.variables.find((v) => v.name === "podSecurity")?.schema?.properties?.["admission"]?.default);
  return oneOf(admissionLevels, d) ? d : "privileged";
}

export const useAdmissionDefault = (className: string): AdmissionLevel =>
  admissionDefault(useClasses().data?.find((c) => c.name === className));

/** podSecurityOf reads a cluster's podSecurity variable, with the class's defaults for what it leaves out. */
export function podSecurityOf(v: unknown, unset: AdmissionLevel = "privileged"): PodSecurity {
  const r = record(v);
  const admission = text(r["admission"]);
  const kyverno = text(r["kyverno"]);
  return {
    admission: oneOf(admissionLevels, admission) ? admission : unset,
    kyverno: oneOf(kyvernoLevels, kyverno) ? kyverno : "off",
  };
}

export const cisText = (on: boolean): string => (on ? "On" : "Off");

/** cisHint is what a user must know before choosing CIS hardening: it cannot be undone. */
export const cisHint = "Can be switched on later, not off";

/** cisInfo says what CIS hardening costs workloads, beyond the baseline every cluster gets. */
export const cisInfo =
  "Pods run with tight limits and idle shell sessions in pods end after 5 minutes. RKE2 also isolates system namespaces.";

/** enforced is what holds a cluster's pods: CIS hardening has Pod Security Admission enforce restricted, whatever was chosen. */
export function enforced(p: PodSecurity, cis: boolean): PodSecurity {
  return cis ? { ...p, admission: "restricted" } : p;
}

/** podSecurityVariable is the variable for a choice, or undefined for the defaults, which need none. */
export function podSecurityVariable(
  p: PodSecurity,
  unset: AdmissionLevel = "privileged",
): Partial<PodSecurity> | undefined {
  const v: Partial<PodSecurity> = {};
  if (p.admission !== unset) {
    v.admission = p.admission;
  }
  if (p.kyverno !== "off") {
    v.kyverno = p.kyverno;
  }
  return Object.keys(v).length > 0 ? v : undefined;
}

const capitalised = (l: string): string => l.charAt(0).toUpperCase() + l.slice(1);

/**
 * podSecurityText says in a line what holds a cluster's pods to which level. A bare level is Pod
 * Security Admission's.
 */
export function podSecurityText(p: PodSecurity): string {
  const parts: string[] = [];
  if (p.admission !== "privileged") {
    parts.push(capitalised(p.admission));
  }
  if (p.kyverno !== "off") {
    parts.push(`Kyverno ${p.kyverno}`);
  }
  return parts.length > 0 ? parts.join(", ") : "Not enforced";
}

/** PodSecurityFields chooses the level Pod Security Admission and Kyverno each enforce. Under CIS hardening, Kyverno's alone. */
export function PodSecurityFields({
  value,
  onChange,
  cis = false,
}: {
  value: PodSecurity;
  onChange: (p: PodSecurity) => void;
  cis?: boolean;
}): JSX.Element {
  return (
    <>
      <Field
        label="Kubernetes level"
        hint={cis ? "Restricted under CIS hardening" : "Changing it replaces the control-plane nodes"}
        info="Privileged allows every pod. Baseline refuses privileged and host-access pods, Restricted also root."
      >
        {(id) => (
          <select
            id={id}
            value={enforced(value, cis).admission}
            disabled={cis}
            onChange={(e) => {
              if (oneOf(admissionLevels, e.target.value)) {
                onChange({ ...value, admission: e.target.value });
              }
            }}
          >
            {admissionLevels.map((l) => (
              <option key={l} value={l}>
                {levelNames[l]}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Field label="Kyverno" info="Ignores namespace labels and reports what falls short.">
        {(id) => (
          <select
            id={id}
            value={value.kyverno}
            onChange={(e) => {
              if (oneOf(kyvernoLevels, e.target.value)) {
                onChange({ ...value, kyverno: e.target.value });
              }
            }}
          >
            {kyvernoLevels.map((l) => (
              <option key={l} value={l}>
                {levelNames[l]}
              </option>
            ))}
          </select>
        )}
      </Field>
    </>
  );
}
