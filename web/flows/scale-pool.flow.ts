import { cluster, expect, expectOff, sent, test, written } from "./fixture.ts";

test("scales a worker pool through Add to plan and Review plan", async ({ page }) => {
  await page.goto("/clusters/clusters/web");

  await page.getByRole("button", { name: "Scale" }).click();
  const scale = page.getByRole("dialog", { name: "Scale web" });
  await scale.getByLabel("Workers").fill("6");
  const plan = sent(page, "POST", "/api/clusters/clusters/web/plan");
  await scale.getByRole("button", { name: "Add to plan" }).click();
  expect(await written(plan)).toEqual({ workerPools: { "md-0": 6 } });
  await expect(scale).toBeHidden();

  const staged = page.getByRole("region", { name: "Plan" });
  await expect(staged.getByText("1 change in the plan")).toBeVisible();
  await staged.getByRole("button", { name: "Review plan" }).click();

  const review = page.getByRole("dialog", { name: "Review plan" });
  await expect(review.getByText("Adds or removes machines").first()).toBeVisible();
  await expect(review.getByText("All online")).toBeVisible();
  await expect(review.getByText("No problems", { exact: true }).first()).toBeVisible();
  await expect(review.getByRole("row", { name: /Workers 4 6/u })).toBeVisible();

  // The demo applies nothing, so Apply is off up front. The plan stays staged and the dialog usable.
  await expectOff(review.getByRole("button", { name: "Apply" }));
  await review.getByRole("button", { name: "Keep in plan" }).click();
  await expect(review).toBeHidden();
  await expect(staged.getByText("1 change in the plan")).toBeVisible();

  const web = await cluster(page, "web");
  expect(web).toMatchObject({ workers: { desired: 4 }, workerPools: [{ name: "md-0", replicas: 4 }] });
});
