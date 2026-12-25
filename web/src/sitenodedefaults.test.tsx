import { describe, expect, it } from "vitest";

import { newForm, withProposal, type Form } from "./create-form";
import type { ClusterClass, ClusterProposal } from "./types";

const cls: ClusterClass = {
  name: "kubehenge-k3s",
  distribution: "k3s",
  versionFormat: { pattern: ".*" },
  variables: [],
  searchDomains: ["corp.example", "example.org"],
  registryMirrors: [{ registry: "ghcr.io", endpoints: ["https://m1.example", "https://m2.example"] }],
};
const proposal: ClusterProposal = {
  cluster: {
    name: "cluster",
    class: cls.name,
    version: "",
    controlPlaneReplicas: 1,
    workerReplicas: 1,
    variables: {
      registryMirrors: cls.registryMirrors,
      network: { bridge: "vmbr0", prefix: 24, gateway: "10.0.0.1", searchDomains: cls.searchDomains },
    },
  },
  choices: [{ field: "bridge", value: "vmbr0" }],
};
const nothing = (): boolean => false;
const filled = (f: Form, kept = nothing, answer: ClusterProposal | undefined = proposal): Form =>
  withProposal(f, answer, kept, { offered: undefined, perOS: false, cls });
const fresh = (): Form => ({ ...newForm(), bridge: "vmbr0" });

describe("the appliance's site settings in a new cluster", () => {
  it("start its search domains and registry mirrors", () => {
    const form = filled(fresh());
    expect(form.searchDomains).toBe("corp.example, example.org");
    expect(form.registryMirrors).toStrictEqual([
      { registry: "ghcr.io", endpoints: "https://m1.example\nhttps://m2.example", caBundle: "" },
    ]);
  });

  it("give way to what the user set or the cluster started from had", () => {
    expect(filled({ ...fresh(), searchDomains: "mine.example" }).searchDomains).toBe("mine.example");
    const cleared = filled(fresh(), () => true);
    expect([cleared.searchDomains, cleared.registryMirrors]).toStrictEqual(["", []]);
  });

  it("start the search domains of a VLAN from the class", () => {
    const form = filled({ ...fresh(), vlan: "20" });
    expect([form.searchDomains, form.gateway]).toStrictEqual(["corp.example, example.org", ""]);
  });
});
