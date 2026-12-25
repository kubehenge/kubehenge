import { expect, sent, test, written } from "./fixture.ts";

// The demo takes any password, so a wrong password's message has no flow to show here: the Go test
// TestDemoSignsInAgainAfterSignOut holds that, and the interface's own tests hold the message.
test("signs out and in again", async ({ page }) => {
  await page.goto("/");
  // The sidebar has a heading of the same name, so it is the page's own that is looked for.
  const list = page.locator("#content").getByRole("heading", { name: "Clusters", exact: true });
  await expect(list).toBeVisible();

  for (const password of ["first", "second"]) {
    const out = sent(page, "DELETE", "/api/session");
    await page.getByRole("button", { name: /^Account/u }).click();
    await page.getByRole("button", { name: "Sign out" }).click();
    expect(await written(out)).toBeNull();
    await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible();
    await expect(list).toBeHidden();

    await page.getByLabel("User name").fill("admin");
    await page.getByLabel("Password").fill(password);
    await expect(page.getByLabel("Realm")).toHaveValue("pve");
    const signIn = sent(page, "POST", "/api/session");
    await page.getByRole("button", { name: "Sign in" }).click();
    expect((await signIn).postDataJSON()).toEqual({ username: "admin", realm: "pve", password });
    await expect(list).toBeVisible();
    await expect(page.getByRole("link", { name: "payments", exact: true })).toBeVisible();
  }
});
