import { request } from "./api";
import type { Effect } from "./types";

export type RequestState =
  | "waiting"
  | "delayed"
  | "acting"
  | "done"
  | "failed"
  | "refused"
  | "withdrawn"
  | "cancelled"
  | "outdated"
  | "unknown";

export interface Thing {
  kind: string;
  name: string;
}

export interface Preview {
  read?: { kind: string; name: string }[] | null;
  touched?: Thing[] | null;
  lost?: Thing[];
  kept?: Thing[];
  changes?: { name: string; old?: string; new?: string }[];
  warnings?: { code: string; text: string; stops?: boolean }[];
  controlPlane?: boolean;
  effect?: Effect;
  replaced?: number;
  added?: number;
  removed?: number;
}

export interface Input {
  field: string;
  value: string;
  hidden?: boolean;
}

export interface AssistantRequest {
  id: string;
  assistant: string;
  person: string;
  title: string;
  action?: string;
  reason?: string;
  answers?: Record<string, string>;
  clusters?: string[];
  preview: Preview;
  input?: Input[];
  secrets?: string[];
  cannotApprove?: string;
  once?: string;
  confirm?: string;
  state: RequestState;
  digest: string;
  created: string;
  finished?: string;
  held?: string;
  loses?: boolean;
  runsAt?: string;
  by?: string;
  note?: string;
  outcome?: string;
}

export interface Decision {
  confirm: string;
  note: string;
  digest?: string;
  answers?: Record<string, string>;
  secrets?: Record<string, string>;
}

export const approved = (q: AssistantRequest): boolean => q.state === "waiting" && (q.by ?? "") !== "";

export const toDecide = (q: AssistantRequest): boolean =>
  q.state === "delayed" || (q.state === "waiting" && !approved(q));

export const live = (q: AssistantRequest): boolean => toDecide(q) || approved(q) || q.state === "acting";

const all = "/api/assistants/requests";
const one = (id: string, rest: string): string => `${all}/${encodeURIComponent(id)}${rest}`;

export async function listRequests(): Promise<AssistantRequest[]> {
  const { requests } = await request<{ requests: AssistantRequest[] }>("GET", all);
  return requests;
}

export const followRequest = (id: string): Promise<AssistantRequest> => request("GET", one(id, "?wait=true"));

export const approveRequest = (id: string, decision: Decision): Promise<AssistantRequest> =>
  request("POST", one(id, "/approve"), decision);

export const refuseRequest = (id: string, decision: Decision): Promise<AssistantRequest> =>
  request("POST", one(id, "/refuse"), decision);
