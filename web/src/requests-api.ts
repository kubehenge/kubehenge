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
  /** A replaced machine is a control-plane node. */
  controlPlane?: boolean;
  /** What a change does to the machines, and to how many, where the plan knows. */
  effect?: Effect;
  replaced?: number;
  added?: number;
  removed?: number;
}

/** Input is one value the assistant wrote. A hidden one may be a secret. */
export interface Input {
  field: string;
  value: string;
  hidden?: boolean;
}

/** AssistantRequest is one change an assistant has asked for. */
export interface AssistantRequest {
  id: string;
  assistant: string;
  person: string;
  title: string;
  /** The tool's action, such as delete_cluster. */
  action?: string;
  reason?: string;
  /** What the assistant answered for the person, each by its question's name. */
  answers?: Record<string, string>;
  /** Each as namespace/name. */
  clusters?: string[];
  preview: Preview;
  /** Every value the assistant wrote that will run. */
  input?: Input[];
  /** The names of the secrets the approver enters. */
  secrets?: string[];
  /** Why the reader may not approve, set only when they may not. */
  cannotApprove?: string;
  /** A new API token, answered this one time. */
  once?: string;
  /** What the approver types, when anything. */
  confirm?: string;
  state: RequestState;
  /** Names the preview shown, which an approval is for. */
  digest: string;
  created: string;
  finished?: string;
  /** Why an open request has not run. */
  held?: string;
  /** Whether it loses something and so runs on its own at runsAt. */
  loses?: boolean;
  /** When a delayed request runs. */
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

/** approved tells whether a person approved a request that has not run yet. */
export const approved = (q: AssistantRequest): boolean => q.state === "waiting" && (q.by ?? "") !== "";

/** toDecide tells whether a person may still approve or refuse a request. */
export const toDecide = (q: AssistantRequest): boolean =>
  q.state === "delayed" || (q.state === "waiting" && !approved(q));

/** live tells whether a request still waits or runs. */
export const live = (q: AssistantRequest): boolean => toDecide(q) || approved(q) || q.state === "acting";

const all = "/api/assistants/requests";
const one = (id: string, rest: string): string => `${all}/${encodeURIComponent(id)}${rest}`;

export async function listRequests(): Promise<AssistantRequest[]> {
  const { requests } = await request<{ requests: AssistantRequest[] }>("GET", all);
  return requests;
}

/** followRequest reads a request once it has ended, or as it stands after a while. */
export const followRequest = (id: string): Promise<AssistantRequest> => request("GET", one(id, "?wait=true"));

export const approveRequest = (id: string, decision: Decision): Promise<AssistantRequest> =>
  request("POST", one(id, "/approve"), decision);

export const refuseRequest = (id: string, decision: Decision): Promise<AssistantRequest> =>
  request("POST", one(id, "/refuse"), decision);
