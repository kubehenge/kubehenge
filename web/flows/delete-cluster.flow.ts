import { cluster, expect, expectOff, test } from "./fixture.ts";

test("deletes a cluster once its name is typed", async ({ page }) => {
  await page.goto("/clusters/clusters/web");

  await page.getByRole("button", { name: "More actions" }).click();
  await page.getByRole("button", { name: "Delete", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Delete cluster web" });
  await expect(dialog.getByText("Deletes its machines and persistent volumes")).toBeVisible();
  await expect(dialog.getByText("Backups stay in the target.")).toBeVisible();

  const confirm = dialog.getByRole("button", { name: "Delete cluster" });
  await expect(confirm).toBeDisabled();
  await dialog.getByLabel("Confirm name").fill("wep");
  await expect(confirm).toBeDisabled();
  await dialog.getByLabel("Confirm name").fill("web");
  await expectOff(confirm);

  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();
  await page.goto("/");
  await expect(page.getByRole("link", { name: "web", exact: true })).toBeVisible();
  expect(await cluster(page, "web")).toMatchObject({ name: "web", deleting: false });
});
