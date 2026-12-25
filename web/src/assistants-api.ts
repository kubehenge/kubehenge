import { ApiError, noAnswer } from "./api";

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
  let res: Response;
  try {
    res = await fetch("/api/assistants/actions", { credentials: "same-origin" });
  } catch {
    throw new ApiError(0, noAnswer);
  }
  if (!res.ok) {
    throw new ApiError(res.status, res.statusText);
  }
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the server's declared answer
  return (await res.json()) as AssistantActions;
}
