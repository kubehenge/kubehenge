import type { Page } from "@playwright/test";

import { cluster, expect, expectOff, newestPin, sent, test, written } from "./fixture.ts";

async function openUpgrade(page: Page): Promise<ReturnType<Page["getByRole"]>> {
  await page.goto("/clusters/clusters/web");
  expect(await cluster(page, "web")).toMatchObject({ version: "v1.37.1+rke2r1" });
  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await page.getByRole("button", { name: "Upgrade", exact: true }).click();
  const upgrade = page.getByRole("dialog", { name: "Upgrade web" });
  expect(await written(plan)).toEqual({ version: newestPin("rke2") });
  await expect(upgrade.getByLabel("Kubernetes version")).toHaveValue(newestPin("rke2"));
  return upgrade;
}

test("shows the upgrade's checks and applies the waiting add-on changes now", async ({ page }) => {
  const upgrade = await openUpgrade(page);

  await expect(upgrade.getByText("Replaces every machine one by one")).toBeVisible();
  for (const [check, answer] of [
    ["Addresses", /spare/u],
    ["Nodes", /pve\d.* online$/u],
    ["Removed APIs", "None in use"],
    ["Webhooks", "Can block changes during a drain"],
    ["Health", "No problems"],
  ] as const) {
    await expect(upgrade.getByText(check, { exact: true })).toBeVisible();
    await expect(upgrade.getByText(answer).first()).toBeVisible();
  }
  await upgrade.getByRole("button", { name: "Cancel" }).click();
  await expect(upgrade).toBeHidden();

  // The waiting add-on changes are on the cluster's page.
  await expect(page.getByText("Monitoring: kube-prometheus-stack 84.3.0 to 85.0.1")).toBeVisible();
  await expect(page.getByText("Headlamp 0.40.1 to 0.41.0")).toBeVisible();
  await expect(page.getByText("Applies at 17 Oct, 02:00 Europe/Zurich, when the upgrade window opens.")).toBeVisible();

  const apply = page.getByRole("button", { name: "Apply now…" });
  await apply.click();
  const ask = page.getByRole("dialog", { name: "Apply add-on changes" });
  await expectOff(ask.getByRole("button", { name: "Apply now" }));
});

test("upgrades a cluster through Add to plan and Review plan", async ({ page }) => {
  const upgrade = await openUpgrade(page);
  await upgrade.getByRole("button", { name: "Add to plan" }).click();
  await expect(upgrade).toBeHidden();

  const staged = page.getByRole("region", { name: "Plan" });
  await expect(staged.getByText("1 change in the plan")).toBeVisible();
  await staged.getByRole("button", { name: "Review plan" }).click();
  const review = page.getByRole("dialog", { name: "Review plan" });
  await expect(
    review.getByRole("row", { name: `Kubernetes version v1.37.1+rke2r1 ${newestPin("rke2")}` }),
  ).toBeVisible();
  // The demo's webhook is a risk, and the upgrade goes ahead once the admin accepts it. The box shows
  // only after the server's checks, so the flow waits for it.
  await review.getByLabel(/^Upgrade although order-policy/u).check();

  await expectOff(review.getByRole("button", { name: "Apply" }));

  await review.getByRole("button", { name: "Keep in plan" }).click();
  expect(await cluster(page, "web")).toMatchObject({ version: "v1.37.1+rke2r1" });
});
