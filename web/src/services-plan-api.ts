import { request, requestAgainst } from "./api";

export type ServiceName = "registry" | "backups" | "metrics" | "logs" | "argocd" | "scanning";

export const serviceOrder: ServiceName[] = ["registry", "backups", "metrics", "logs", "argocd", "scanning"];

export const serviceNames: Record<ServiceName, string> = {
  registry: "Registry",
  backups: "Backups",
  metrics: "Metrics",
  logs: "Logs",
  argocd: "Argo CD",
  scanning: "Scanning",
};

type VariableFields = Record<string, Record<string, unknown>>;

export interface PlanTick {
  service: ServiceName;
  on: boolean;
  start: boolean;
  why?: string;
  memoryMiB?: number;
  set?: VariableFields;
  unset?: VariableFields;
}

export interface PlanRow {
  namespace: string;
  name: string;
  state?: string;
  message?: string;
  variables?: VariableFields;
  generation: number;
  live: boolean;
  own?: string;
  ticks?: PlanTick[];
}

const clusterPath = (r: PlanRow): string =>
  `/api/clusters/${encodeURIComponent(r.namespace)}/${encodeURIComponent(r.name)}`;

export const servicesPlan = (): Promise<PlanRow[]> => request("GET", "/api/services/plan");

export const connectServices = (r: PlanRow, changes: { tick: PlanTick; on: boolean }[]): Promise<unknown> => {
  const variables: VariableFields = {};
  for (const { tick, on } of changes) {
    for (const [name, fields] of Object.entries((on ? tick.set : tick.unset) ?? {})) {
      variables[name] = { ...r.variables?.[name], ...variables[name], ...fields };
    }
  }
  return requestAgainst("PATCH", clusterPath(r), { body: { variables }, generation: r.generation });
};

export const applyServices = (r: PlanRow): Promise<unknown> => request("POST", `${clusterPath(r)}/services-apply`);
