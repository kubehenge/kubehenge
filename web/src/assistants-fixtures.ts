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
  Upkeep: care,
  Backup: changes,
  Scale: changes,
  Create: changes,
  Upgrade: changes,
  Settings: changes,
  Machines: changes,
  "Data loss": guarded,
  Security: guarded,
  Appliance: guarded,
});

export const actions: AssistantActions = {
  categories: [
    { name: "Read", actions: [{ name: "get_request", title: "Get a request", switch: false }] },
    { name: "Logs", actions: [action("get_logs", "Read logs")] },
    {
      name: "Secrets",
      actions: [action("get_kubeconfig", "Get the kubeconfig")],
    },
    {
      name: "Upkeep",
      actions: [action("reboot_node", "Reboot a node"), action("silence_alerts", "Silence alerts")],
    },
    {
      name: "Data loss",
      actions: [
        {
          ...action("delete_cluster", "Delete a cluster"),
          loses: true,
          canLose: true,
        },
      ],
    },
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
  created: "2026-01-01T00:00:00Z",
  ends: "2026-02-01T00:00:00Z",
  lastUse: "0001-01-01T00:00:00Z",
  mine: true,
};

export const listing: Assistants = {
  key: true,
  oauth: true,
  address: "https://kubehenge.example",
  version: "0.9.0",
  fingerprint: "3F:A2:9C:41:7B:0E:55:D8:12:6A:F4:90:3C:BB:27:E1:88:5D:04:9A:C6:73:1F:EE:42:B5:60:0D:97:2C:A8:14",
  privateCA: false,
  administrator: false,
  forbidAllowed: false,
  grants: [],
};
