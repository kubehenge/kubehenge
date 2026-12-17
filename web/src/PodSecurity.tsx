import type { JSX } from "react";

import { Field } from "./ui";
import { oneOf, record, text } from "./values";

export const admissionLevels = ["privileged", "baseline", "restricted"] as const;
export type AdmissionLevel = (typeof admissionLevels)[number];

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

export function podSecurityOf(v: unknown): PodSecurity {
  const r = record(v);
  const admission = text(r["admission"]);
  const kyverno = text(r["kyverno"]);
  return {
    admission: oneOf(admissionLevels, admission) ? admission : "baseline",
    kyverno: oneOf(kyvernoLevels, kyverno) ? kyverno : "off",
  };
}

export const cisText = (on: boolean): string => (on ? "On" : "Off");

export const cisHint = "Can be switched on later, not off";

export const cisInfo =
  "Pods run with tight limits and idle shell sessions in pods end after 5 minutes. RKE2 also isolates system namespaces.";

export function enforced(p: PodSecurity, cis: boolean): PodSecurity {
  return cis ? { ...p, admission: "restricted" } : p;
}

export function podSecurityVariable(p: PodSecurity): Partial<PodSecurity> | undefined {
  const v: Partial<PodSecurity> = {};
  if (p.admission !== "baseline") {
    v.admission = p.admission;
  }
  if (p.kyverno !== "off") {
    v.kyverno = p.kyverno;
  }
  return Object.keys(v).length > 0 ? v : undefined;
}

const capitalised = (l: string): string => l.charAt(0).toUpperCase() + l.slice(1);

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
        info="Kubernetes refuses pods that break the level. Baseline stops privileged and host-access pods, Restricted also root."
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
