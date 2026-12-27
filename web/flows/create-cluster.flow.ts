import type { Page } from "@playwright/test";

import { cluster, expect, expectOff, newestPin, sent, test, written } from "./fixture.ts";

// What each step shows that no other step does.
const steps = [
  ["Network", "Bridge"],
  ["Machines", "Storage"],
  ["Add-ons", "Install Headlamp"],
  ["Policies", "Upgrade automatically"],
] as const;

// What the wizard sends for a copy of ci named fresh: the name, the version and the 3 workers the
// test sets or keeps, and the demo's own defaults for the rest.
const k3s = newestPin("k3s");

const freshCluster = {
  name: "fresh",
  class: "kubehenge-k3s",
  version: k3s,
  controlPlaneReplicas: 1,
  workerReplicas: 3,
  variables: {
    controlPlaneEndpoint: "10.20.70.61",
    network: {
      bridge: "vmbr0",
      ipFamilies: ["IPv4"],
      addresses: ["10.20.70.62-10.20.70.66"],
      prefix: 24,
      gateway: "10.20.70.1",
      dnsServers: ["10.20.0.53"],
    },
    storage: "local-lvm",
    controlPlaneMachine: { cores: 4, memoryMiB: 8192, diskGiB: 40 },
    workerMachine: { cores: 4, memoryMiB: 16_384, diskGiB: 80 },
    nodeOS: { family: "almalinux", release: "10" },
    firewall: { enabled: true },
    cni: "cilium",
    headlamp: { enabled: true },
    backups: {
      enabled: true,
      target: "offsite",
      sharedCredential: true,
      schedule: "0 2 * * *",
      timeZone: "Europe/Zurich",
      retentionDays: 7,
      volumes: "all",
    },
    etcdSnapshots: { enabled: true, schedule: "0 */12 * * *", timeZone: "Europe/Zurich", keep: 14 },
    oidc: [],
    upgrades: {
      mode: "patch",
      window: { start: "02:00", durationMinutes: 240, timeZone: "Europe/Zurich", weekdays: ["Sat"] },
    },
  },
};

async function startFromCI(page: Page, name: string): Promise<void> {
  await page.goto("/clusters/new");
  await page.getByLabel("Start from").selectOption({ label: "ci" });
  await page.getByLabel("Name", { exact: true }).fill(name);
}

const stepButton = (page: Page, name: string): ReturnType<Page["getByRole"]> =>
  page.getByRole("navigation", { name: "Steps" }).getByRole("button", { name, exact: true });

test("is refused a name that is in use on the first step", async ({ page }) => {
  await page.goto("/clusters/new");
  await page.getByLabel("Name", { exact: true }).fill("web");
  await page.getByLabel("Distribution", { exact: true }).selectOption({ label: "k3s" });
  await expect(page.getByText("web is in use. Enter another name.")).toBeVisible();

  await page.getByRole("button", { name: "Next" }).click();
  await expect(stepButton(page, "General")).toHaveAttribute("aria-current", "step");
  await expect(page.getByText("Bridge", { exact: true })).toBeHidden();

  await page.getByLabel("Name", { exact: true }).fill("fresh");
  await expect(page.getByText("is in use")).toBeHidden();
});

test("creates a cluster through each step to the confirmation", async ({ page }) => {
  await startFromCI(page, "fresh");
  await expect(stepButton(page, "General")).toHaveAttribute("aria-current", "step");

  for (const [step, shows] of steps) {
    await page.getByRole("button", { name: "Next" }).click();
    await expect(stepButton(page, step)).toHaveAttribute("aria-current", "step");
    await expect(page.getByText(shows).first()).toBeVisible();
    // Each step opens with the card's heading in view.
    await expect(page.getByRole("heading", { name: "Create cluster" })).toBeInViewport();
    if (step === "Network") {
      // Next holds until the free addresses are in and the API address is picked.
      await expect(page.getByLabel("API address")).toHaveValue("10.20.70.61");
    }
  }

  const dryRun = sent(page, "POST", "/api/clusters?dryRun=All");
  await page.getByRole("button", { name: "Next" }).click();
  await expect(stepButton(page, "Confirm")).toHaveAttribute("aria-current", "step");
  expect(await written(dryRun)).toEqual(freshCluster);

  const summary = page.locator(".wizard-body");
  const checks = summary.getByLabel("Before creating");
  await expect(checks.getByText("Valid", { exact: true })).toBeVisible();
  await expect(checks.getByText("Needs a storage access key", { exact: true })).toBeHidden();
  for (const [label, value] of [
    ["Name", "fresh"],
    ["Distribution", "k3s"],
    ["Kubernetes version", k3s],
    ["Workers", "3"],
    ["API address", "10.20.70.61"],
    ["Pod network", "Cilium"],
  ] as const) {
    await expect(summary.getByText(label, { exact: true }).first()).toBeVisible();
    await expect(summary.getByText(value, { exact: true }).first()).toBeVisible();
  }

  // The demo refuses the creation itself, so the page stays on the confirmation and nothing is listed.
  await expectOff(page.getByRole("button", { name: "Create", exact: true }));
  await expect(stepButton(page, "Confirm")).toHaveAttribute("aria-current", "step");
  expect(await cluster(page, "fresh")).toBeUndefined();
});
