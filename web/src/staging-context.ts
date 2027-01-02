import { createContext, use } from "react";

import type { ChangeRequest, Cluster, Plan } from "./types";

export interface Staging {
  staged:
    | {
        req: ChangeRequest;
        plan: Plan;
        generation: number;
        seen: Record<string, string>;
        clashes: string[];
      }
    | undefined;
  stage: (req: ChangeRequest) => Promise<void>;
  remove: (setting: string) => Promise<void>;
  discard: () => void;
  apply: (accepted?: ChangeRequest) => Promise<boolean>;
}

export const stageLabel = "Add to plan";

export const StagingContext = createContext<Staging | null>(null);

export function useStaging(): Staging | null {
  return use(StagingContext);
}

const keptKey = (c: Cluster): string => `kubehenge-plan-${c.namespace}/${c.name}`;

function isKept(v: unknown): v is NonNullable<Staging["staged"]> {
  return (
    typeof v === "object" &&
    v !== null &&
    "req" in v &&
    "plan" in v &&
    "generation" in v &&
    "seen" in v &&
    "clashes" in v
  );
}

export function readKept(c: Cluster): Staging["staged"] {
  try {
    const text = sessionStorage.getItem(keptKey(c));
    const parsed: unknown = text === null ? undefined : JSON.parse(text);
    return isKept(parsed) ? parsed : undefined;
  } catch {
    return undefined;
  }
}

export const hasKeptPlan = (c: Cluster): boolean => readKept(c) !== undefined;

export function keep(c: Cluster, staged: Staging["staged"]): void {
  try {
    if (staged === undefined) {
      sessionStorage.removeItem(keptKey(c));
    } else {
      sessionStorage.setItem(keptKey(c), JSON.stringify(staged));
    }
  } catch {}
}
