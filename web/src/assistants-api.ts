import { request } from "./api";

export type Category =
  | "Read"
  | "Logs"
  | "Secrets"
  | "Care"
  | "Backup"
  | "Scale"
  | "Create"
  | "Upgrade"
  | "Settings"
  | "Repair"
  | "Destroy"
  | "Trust"
  | "Platform";

export type State = "off" | "on" | "approval" | "allowed";

export interface AssistantActions {
  categories: { name: Category; actions: { name: string; title: string; switch: boolean }[] }[];
  choices: { name: string; states: Record<Category, State> }[];
}

export async function assistantActions(): Promise<AssistantActions> {
  return request("GET", "/api/assistants/actions");
}
