import type { Locator, Page } from "@playwright/test";

import { cluster, expect, expectOff, isRecord, sent, test, written } from "./fixture.ts";

const staged = (page: Page): Locator => page.getByRole("region", { name: "Plan" });

// Opens the plan, where Apply is off in the demo, and keeps the plan.
async function reviewStaged(page: Page): Promise<void> {
  await staged(page).getByRole("button", { name: "Review plan" }).click();
  const review = page.getByRole("dialog", { name: "Review plan" });
  await expectOff(review.getByRole("button", { name: "Apply" }));
  await review.getByRole("button", { name: "Keep in plan" }).click();
}

async function variables(page: Page): Promise<Record<string, unknown>> {
  const found = (await cluster(page, "web"))?.["variables"];
  if (!isRecord(found)) {
    throw new Error("the demo's web cluster has no variables");
  }
  return found;
}

test("turns Istio on and discards the change", async ({ page }) => {
  await page.goto("/clusters/clusters/web/options");
  const turnOn = page.getByRole("button", { name: "Turn on Istio" });
  await expect(turnOn).toBeVisible();

  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await turnOn.click();
  expect(await written(plan)).toEqual({ variables: { istio: { enabled: true } } });
  await expect(page.getByRole("button", { name: "Turn off Istio" })).toBeVisible();
  await expect(staged(page).getByText("1 change in the plan")).toBeVisible();
  await expect(staged(page).getByText("Istio: Off to On, ambient mode")).toBeVisible();

  await reviewStaged(page);
  expect(await variables(page)).not.toHaveProperty("istio");

  await staged(page).getByRole("button", { name: "Discard" }).click();
  await page.getByRole("dialog", { name: "Discard plan" }).getByRole("button", { name: "Discard plan" }).click();
  await expect(staged(page)).toBeHidden();
  await expect(turnOn).toBeVisible();
});

test("turns certificates on through Add to plan", async ({ page }) => {
  await page.goto("/clusters/clusters/web/options");
  await page.getByRole("button", { name: "Edit certificates" }).click();
  const dialog = page.getByRole("dialog", { name: "Edit certificates" });
  await dialog.getByLabel("Issue certificates").check();
  await dialog.getByLabel("Domain").fill("apps.example.com");
  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await dialog.getByRole("button", { name: "Add to plan" }).click();
  expect(await written(plan)).toEqual({
    variables: {
      certificates: {
        enabled: true,
        issuer: "acme-dns01",
        domain: "apps.example.com",
        dns01: { provider: "cloudflare" },
      },
    },
  });
  await expect(dialog).toBeHidden();
  await expect(staged(page).getByText("1 change in the plan")).toBeVisible();
  await reviewStaged(page);
  expect(await variables(page)).not.toHaveProperty("certificates");
});

test("turns Headlamp off through Add to plan", async ({ page }) => {
  await page.goto("/clusters/clusters/web/options");
  await page.getByRole("button", { name: "Edit Headlamp" }).click();
  const dialog = page.getByRole("dialog", { name: "Edit Headlamp" });
  await dialog.getByLabel("Install Headlamp").uncheck();
  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await dialog.getByRole("button", { name: "Add to plan" }).click();
  expect(await written(plan)).toEqual({ variables: { headlamp: { enabled: false } } });
  await expect(dialog).toBeHidden();
  await expect(staged(page).getByText("1 change in the plan")).toBeVisible();

  await reviewStaged(page);
  expect(await variables(page)).toMatchObject({ headlamp: { enabled: true } });
});
