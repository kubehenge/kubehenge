import { describe, expect, it } from "vitest";

import { meshText } from "./ClusterMesh";
import { changeLines, planRows, settingsOfRow, shownChanges } from "./plan-rows";
import type { Cluster } from "./types";

const base: Cluster = {
  namespace: "default",
  name: "web",
  class: "kubehenge-k3s",
  distribution: "k3s",
  version: "v1.36.5+k3s1",
  generation: 1,
  created: "2026-01-01T00:00:00Z",
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 4, ready: 4, available: 4, upToDate: 4 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 4 }],
  variables: { workerMachine: { cores: 4, memoryMiB: 8192, diskGiB: 40 } },
  pool: "/pool/kubehenge/default.web",
  allowed: { change: true, kubeconfig: false },
  machines: [],
};

describe("the plan's lines", () => {
  it("name a pool's resize once, with only the size that changes", () => {
    const after: Cluster = { ...base, variables: { workerMachine: { cores: 8, memoryMiB: 8192, diskGiB: 40 } } };
    const changes = [{ setting: "pools", effect: "all" as const }];
    expect(changeLines({ before: base, after }, changes)).toStrictEqual(["Workers pool: 4 cores to 8 cores"]);
    expect(planRows({ before: base, after }, changes).map((r) => [r.label, r.now, r.after])).toContainEqual([
      "Workers pool",
      "4 cores",
      "8 cores",
    ]);
  });

  it("show a new pool's labels and taints", () => {
    const added = {
      name: "md-1",
      class: "worker",
      replicas: 1,
      nodes: { labels: [{ key: "team", value: "a" }], taints: [] },
    };
    const after: Cluster = { ...base, workerPools: [...base.workerPools, added] };
    const lines = changeLines({ before: base, after }, [{ setting: "pools", effect: "none" as const }]);
    expect(lines.join("\n")).toContain("labels");
  });

  it("list the firewall and its groups as one row", () => {
    const changes = [
      { setting: "firewall", effect: "none" as const },
      { setting: "securityGroups", effect: "none" as const },
    ];
    expect(shownChanges(changes).map((c) => c.setting)).toStrictEqual(["firewall"]);
    expect(settingsOfRow("firewall")).toStrictEqual(["firewall", "securityGroups"]);
    expect(settingsOfRow("csi")).toStrictEqual(["csi"]);
  });
});

describe("the Cluster Mesh summary", () => {
  it("names the peers a change chose before the controller has read them", () => {
    const staged: Cluster = { ...base, variables: { clusterMesh: { enabled: true, peers: ["ci", "data"] } } };
    expect(meshText(staged)).toBe("On, peers ci, data");
    expect(meshText({ ...base, variables: { clusterMesh: { enabled: true } } })).toBe("On, no peers");
  });
});
