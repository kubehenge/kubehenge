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
  const istio = page.getByRole("switch", { name: "Istio" });
  await expect(istio).not.toBeChecked();

  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await istio.click();
  expect(await written(plan)).toEqual({ variables: { istio: { enabled: true } } });
  await expect(istio).toBeChecked();
  await expect(staged(page).getByText("1 change in the plan")).toBeVisible();
  await expect(staged(page).getByText("Istio: Off to On, ambient mode")).toBeVisible();

  await reviewStaged(page);
  expect(await variables(page)).not.toHaveProperty("istio");

  await staged(page).getByRole("button", { name: "Discard" }).click();
  await page.getByRole("dialog", { name: "Discard plan" }).getByRole("button", { name: "Discard plan" }).click();
  await expect(staged(page)).toBeHidden();
  await expect(istio).not.toBeChecked();
});

test("turns certificates on through Add to plan", async ({ page }) => {
  await page.goto("/clusters/clusters/web/options");
  await page.getByRole("switch", { name: "Certificates" }).click();
  const dialog = page.getByRole("dialog", { name: "Edit certificates" });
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

test("turns Headlamp off straight into the plan", async ({ page }) => {
  await page.goto("/clusters/clusters/web/options");
  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await page.getByRole("switch", { name: "Headlamp" }).click();
  expect(await written(plan)).toEqual({ variables: { headlamp: { enabled: false } } });
  await expect(staged(page).getByText("1 change in the plan")).toBeVisible();

  await reviewStaged(page);
  expect(await variables(page)).toMatchObject({ headlamp: { enabled: true } });
});
