import { request } from "./api";

export interface PlanRow {
  namespace: string;
  name: string;
  registry: boolean;
  state?: string;
  message?: string;
  shared?: { registry?: boolean };
  live: boolean;
  why?: string;
  own?: string;
}

const clusterPath = (r: PlanRow): string =>
  `/api/clusters/${encodeURIComponent(r.namespace)}/${encodeURIComponent(r.name)}`;

export const servicesPlan = (): Promise<PlanRow[]> => request("GET", "/api/services/plan");

export const connectRegistry = (r: PlanRow, registry: boolean): Promise<unknown> =>
  request("PATCH", clusterPath(r), { variables: { sharedServices: { ...r.shared, registry } } });

export const applyServices = (r: PlanRow): Promise<unknown> => request("POST", `${clusterPath(r)}/services-apply`);
