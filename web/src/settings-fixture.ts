import type { ManagementSettings } from "./types";

export const minimalSettings: ManagementSettings = {
  nodes: ["pve1"],
  imageDatastore: "local",
  vmDatastore: "local-lvm",
  bridge: "vmbr0",
  nodeAddresses: ["192.0.2.11/24"],
  apiAddress: "192.0.2.10",
  gateway: "192.0.2.1",
  dnsServers: ["192.0.2.1"],
  workloadDatastores: ["local-lvm"],
  workloadBridges: ["vmbr0"],
  bootstrapDatastore: "local-lvm",
};

const storage = (name: string) => ({
  storage: name,
  node: "pve1",
  shared: false,
  content: ["iso", "import", "images"],
  avail: 90,
  total: 100,
  usable: true,
});

export const offered = {
  "GET /api/proxmox/nodes": { body: [{ node: "pve1", online: true }] },
  "GET /api/proxmox/storages": { body: [storage("local"), storage("local-lvm")] },
  "GET /api/proxmox/nodes/pve1/bridges": { body: [{ bridge: "vmbr0", node: "pve1", vlanAware: false, usable: true }] },
};
