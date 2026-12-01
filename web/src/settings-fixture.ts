import type { ManagementSettings } from "./types";

/** The least settings the management cluster is saved with, for tests that only need them to exist. */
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
