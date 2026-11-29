import { describe, expect, it } from "vitest";

import { newForm, withSiteDefaults } from "./create-form";
import type { ClusterClass } from "./types";

const cls: ClusterClass = {
  name: "kubehenge-k3s",
  distribution: "k3s",
  versionFormat: { pattern: ".*" },
  variables: [],
  searchDomains: ["corp.example", "example.org"],
  registryMirrors: [{ registry: "ghcr.io", endpoints: ["https://m1.example", "https://m2.example"] }],
};
const nothing = (): boolean => false;

describe("the appliance's site settings in a new cluster", () => {
  it("start its search domains and registry mirrors", () => {
    const form = withSiteDefaults(newForm(), cls, nothing);
    expect(form.searchDomains).toBe("corp.example, example.org");
    expect(form.registryMirrors).toStrictEqual([
      { registry: "ghcr.io", endpoints: "https://m1.example\nhttps://m2.example", caBundle: "" },
    ]);
  });

  it("give way to what the user set or the cluster started from had", () => {
    const own = { ...newForm(), searchDomains: "mine.example" };
    expect(withSiteDefaults(own, cls, nothing).searchDomains).toBe("mine.example");
    const cleared = withSiteDefaults(newForm(), cls, () => true);
    expect([cleared.searchDomains, cleared.registryMirrors]).toStrictEqual(["", []]);
  });

  it("leave a class without site settings alone", () => {
    expect(withSiteDefaults(newForm(), { ...cls, searchDomains: [], registryMirrors: [] }, nothing)).toStrictEqual(
      newForm(),
    );
  });
});
