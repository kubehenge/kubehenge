import { request } from "./api";
import type { Cluster } from "./types";

export type Category =
  | "Read"
  | "Logs"
  | "Secrets"
  | "Upkeep"
  | "Backup"
  | "Scale"
  | "Create"
  | "Upgrade"
  | "Settings"
  | "Machines"
  | "Data loss"
  | "Security"
  | "Appliance";

export type State = "off" | "on" | "approval" | "allowed";

export type Switches = Record<string, State>;

/** Loss is what an allowed change that loses something does. */
export type Loss = "now" | "wait" | "ask";

export interface AssistantActions {
  categories: {
    name: Category;
    actions: { name: string; title: string; switch: boolean; loses?: boolean; canLose?: boolean }[];
  }[];
  choices: { name: string; states: Record<Category, State> }[];
}

export interface Grant {
  id: string;
  person: string;
  name: string;
  made: "key" | "oauth";
  client?: string;
  switches: Switches;
  loss?: Loss;
  created: string;
  ends?: string;
  lastUse: string;
  stopped?: boolean;
  signedOut?: boolean;
  mine: boolean;
}

export interface Assistants {
  key: boolean;
  oauth: boolean;
  why?: string;
  address: string;
  version: string;
  /** fingerprint is of the certificate served, absent behind a proxy. */
  fingerprint?: string;
  privateCA: boolean;
  administrator: boolean;
  forbidAllowed: boolean;
  viewOnly?: boolean;
  lost?: { at: string; why: string };
  grants: Grant[];
  restored?: boolean;
  oldNodes?: string[];
}

export interface NewGrant {
  name: string;
  switches: Switches;
  loss?: Loss | undefined;
  ends?: string | undefined;
}

export interface ConsentRequest {
  client: string;
  user: string;
  redirect: string;
  onward: string;
  again?: string;
  forbidAllowed: boolean;
  viewOnly?: boolean;
}

export type ConsentAnswer =
  | { allow: false }
  | ({ allow: true; new?: true | undefined } & { [K in keyof NewGrant]?: NewGrant[K] | undefined });

export type MarkedCluster = Cluster & { assistantsReadOnly?: boolean };

const base = "/api/assistants";
const grantPath = (id: string): string => `${base}/${encodeURIComponent(id)}`;
const consentPath = (id: string): string => `${base}/consent/${encodeURIComponent(id)}`;

// done makes a call whose answer is not read and may have no body, which request cannot parse.
async function done(method: string, path: string, body?: unknown): Promise<void> {
  try {
    await request(method, path, body);
  } catch (err) {
    if (!(err instanceof SyntaxError)) {
      throw err;
    }
  }
}

export async function assistantActions(): Promise<AssistantActions> {
  return request("GET", `${base}/actions`);
}

export async function listAssistants(): Promise<Assistants> {
  return request("GET", base);
}

export async function createGrant(grant: NewGrant): Promise<{ grant: Grant; key: string }> {
  return request("POST", base, grant);
}

export async function setSwitches(id: string, switches: Switches, loss?: Loss): Promise<void> {
  await done("PUT", `${grantPath(id)}/switches`, { switches, loss });
}

export async function removeGrant(id: string): Promise<void> {
  await done("DELETE", grantPath(id));
}

export async function setStopped(id: string, stopped: boolean): Promise<void> {
  await done("PUT", `${grantPath(id)}/stopped`, { stopped });
}

export async function setEnds(id: string, ends: string | undefined): Promise<void> {
  await done("PUT", `${grantPath(id)}/ends`, { ends });
}

export async function newKey(id: string): Promise<{ grant: Grant; key: string }> {
  return request("PUT", `${grantPath(id)}/key`);
}

export async function stopAll(everyone: boolean): Promise<void> {
  await done("POST", `${base}/stop`, { everyone });
}

export async function setPolicy(forbidAllowed: boolean): Promise<void> {
  await done("PUT", `${base}/policy`, { forbidAllowed });
}

export async function consentRequest(id: string): Promise<ConsentRequest> {
  return request("GET", consentPath(id));
}

export async function answerConsent(id: string, answer: ConsentAnswer): Promise<{ location: string }> {
  return request("POST", consentPath(id), answer);
}

export async function setReadOnly(namespace: string, name: string, readOnly: boolean): Promise<void> {
  const cluster = `/api/clusters/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`;
  await done("PUT", `${cluster}/assistants`, { readOnly });
}
