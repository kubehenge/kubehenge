import { describe, expect, it } from "vitest";

import { backupFieldsOf } from "./Backups";
import { fieldsOf } from "./ClusterUpgrades";
import { newForm, withSiteZone } from "./create-form";
import { etcdFieldsOf } from "./EtcdSnapshots";
import { planRows } from "./plan-rows";
import type { Cluster, ClusterClass } from "./types";
import { browserZone, siteZoneOf } from "./ui";

const classWith = (annotations: Record<string, string>): ClusterClass => ({
  name: "kubehenge-rke2",
  distribution: "rke2",
  versionFormat: { pattern: ".*" },
  annotations,
  variables: [],
});

describe("the site time zone", () => {
  it("is the classes' annotation, empty when they carry none", () => {
    expect(siteZoneOf([])).toBe("");
    expect(siteZoneOf([classWith({})])).toBe("");
    expect(
      siteZoneOf([classWith({ "kubehenge.dev/time-zone": "" }), classWith({ "kubehenge.dev/time-zone": "UTC" })]),
    ).toBe("UTC");
    expect(siteZoneOf([classWith({ "kubehenge.dev/time-zone": "Europe/Zurich" })])).toBe("Europe/Zurich");
  });

  it("starts a new form in the browser's zone", () => {
    expect(newForm().siteZone).toBe(browserZone());
  });

  it("moves the schedules still in the starting zone and leaves the ones the user set", () => {
    const form = newForm();
    const moved = withSiteZone(form, "Asia/Tokyo");
    expect(moved.siteZone).toBe("Asia/Tokyo");
    expect(moved.etcdFields.timeZone).toBe("Asia/Tokyo");
    expect(moved.backupFields.timeZone).toBe("Asia/Tokyo");
    const own = withSiteZone({ ...form, etcdFields: { ...form.etcdFields, timeZone: "America/Lima" } }, "Asia/Tokyo");
    expect(own.etcdFields.timeZone).toBe("America/Lima");
    expect(own.backupFields.timeZone).toBe("Asia/Tokyo");
  });

  it("starts the settings of a cluster that has none in the zone given, and keeps what is in effect", () => {
    expect(backupFieldsOf({ enabled: false }, "Europe/Zurich").timeZone).toBe("Europe/Zurich");
    expect(backupFieldsOf({ enabled: true }, "Europe/Zurich").timeZone).toBe("UTC");
    expect(backupFieldsOf({ enabled: true, timeZone: "Asia/Tokyo" }, "Europe/Zurich").timeZone).toBe("Asia/Tokyo");
    expect(etcdFieldsOf({ enabled: false }, "Europe/Zurich").timeZone).toBe("Europe/Zurich");
    expect(fieldsOf({ mode: "off", nodeImages: false }, "Europe/Zurich").timeZone).toBe("Europe/Zurich");
    expect(fieldsOf({ mode: "patch" }, "Europe/Zurich").timeZone).toBe("UTC");
    expect(fieldsOf({ mode: "patch", window: { timeZone: "Asia/Tokyo" } }, "Europe/Zurich").timeZone).toBe(
      "Asia/Tokyo",
    );
  });

  it("is the one a plan names for a schedule that names none, and none without the class", () => {
    const before: Cluster = {
      namespace: "default",
      name: "web",
      class: "kubehenge-rke2",
      distribution: "rke2",
      version: "v1.36.5",
      generation: 1,
      created: "2026-10-01T00:00:00Z",
      deleting: false,
      phase: "Provisioned",
      available: true,
      conditions: [],
      controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
      workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
      workerPools: [],
      variables: {},
      pool: "/pool/kubehenge/default.web",
      allowed: { change: true, kubeconfig: true },
      machines: [],
    };
    const after = { ...before, variables: { upgrades: { mode: "patch" }, etcdSnapshots: { enabled: true } } };
    const planned = (cls?: ClusterClass): string[] =>
      planRows(
        { before, after },
        [
          { setting: "upgrades", effect: "none" },
          { setting: "etcdSnapshots", effect: "none" },
        ],
        cls,
      ).map((r) => r.after);

    const sited = planned(classWith({ "kubehenge.dev/time-zone": "Pacific/Chatham" }));
    expect(sited[0]).toBe("Patch releases and node images, daily 02:00 for 4 h Pacific/Chatham");
    expect(sited[1]).toContain("(Pacific/Chatham)");
    const cleared = { ...after, variables: { upgrades: { mode: "patch", window: { timeZone: "" } } } };
    const [row] = planRows(
      { before, after: cleared },
      [{ setting: "upgrades", effect: "none" }],
      classWith({ "kubehenge.dev/time-zone": "Pacific/Chatham" }),
    );
    expect(row?.after).toBe("Patch releases and node images, daily 02:00 for 4 h Pacific/Chatham");
    const unread = planned();
    expect(unread[0]).toBe("Patch releases and node images, daily 02:00 for 4 h");
    expect(unread[1]).not.toContain("UTC");
  });
});
