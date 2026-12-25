import type { AssistantActions, Assistants, Category, Grant, State } from "./assistants-api";

const action = (name: string, title: string): { name: string; title: string; switch: boolean } => ({
  name,
  title,
  switch: true,
});

const states = (care: State, changes: State, guarded: State): Record<Category, State> => ({
  Read: "on",
  Logs: "on",
  Secrets: "off",
  Care: care,
  Backup: changes,
  Scale: changes,
  Create: changes,
  Upgrade: changes,
  Settings: changes,
  Repair: changes,
  Destroy: guarded,
  Trust: guarded,
  Platform: guarded,
});

export const actions: AssistantActions = {
  categories: [
    { name: "Read", actions: [{ name: "get_request", title: "Get a request", switch: false }] },
    { name: "Logs", actions: [action("get_logs", "Read logs")] },
    { name: "Secrets", actions: [action("get_kubeconfig", "Get the kubeconfig")] },
    { name: "Care", actions: [action("reboot_node", "Reboot a node"), action("silence_alerts", "Silence alerts")] },
    { name: "Destroy", actions: [action("delete_cluster", "Delete a cluster")] },
  ],
  choices: [
    { name: "Look only", states: states("off", "off", "off") },
    { name: "Ask me first", states: states("approval", "approval", "approval") },
    { name: "Routine on its own", states: states("allowed", "approval", "approval") },
    { name: "Full control", states: states("allowed", "allowed", "allowed") },
  ],
};

export const grant: Grant = {
  id: "g1",
  person: "dev@pve",
  name: "laptop",
  made: "key",
  switches: {
    get_logs: "on",
    get_kubeconfig: "off",
    reboot_node: "approval",
    silence_alerts: "approval",
    delete_cluster: "approval",
  },
  allowedAt: "2026-01-01T00:00:00Z",
  created: "2026-01-01T00:00:00Z",
  ends: "2026-02-01T00:00:00Z",
  lastUse: "0001-01-01T00:00:00Z",
  mine: true,
};

export const listing: Assistants = {
  key: true,
  oauth: true,
  address: "https://kubehenge.example",
  privateCA: false,
  administrator: false,
  forbidAllowed: false,
  grants: [],
  leftTokens: [],
};
