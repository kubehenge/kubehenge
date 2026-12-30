import type { Page } from "@playwright/test";

import { expect, expectOff, refusal, sent, test, written } from "./fixture.ts";

// Each state the demo can show, as its page renders it. The demo's clusters are in pkg/ui/demo-fleet.json.

const severityClass = { Error: /problem-error/u, Warning: /problem-warning/u };

interface Attention {
  severity: keyof typeof severityClass;
  what: string;
  message: string;
  list?: string;
}

async function needsAttention(
  page: Page,
  { severity, what, message, list = "Needs attention" }: Attention,
): Promise<void> {
  const row = page.getByRole("list", { name: list }).getByRole("listitem").filter({ hasText: what });
  await expect(row).toHaveCount(1);
  await expect(row).toHaveClass(severityClass[severity]);
  // The steps hold the whole cause, which the line shortens to its first sentence.
  await row.getByRole("button", { name: /^(?:Fix|Details)\b/u }).click();
  await expect(row).toContainText(message);
}

test("the fleet sorts the clusters by what needs the owner", async ({ page }) => {
  await page.goto("/");
  // The cluster's row in the list, which says why it stands where it does.
  const row = (cluster: string): ReturnType<Page["getByRole"]> =>
    page.getByRole("row").filter({ has: page.getByRole("link", { name: cluster, exact: true }) });
  await expect(page.getByRole("button", { name: "Needs you 3" })).toBeVisible();
  await expect(page.getByRole("button", { name: "In progress 1" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Healthy 4" })).toBeVisible();
  await expect(row("payments")).toContainText("etcd disk slow and 1 more");
  await expect(row("payments").getByRole("link", { name: "1 pod failing" })).toBeVisible();
  await expect(row("legacy")).toContainText("Proxmox VE certificate not trusted and 4 more");
  await expect(row("staging")).toContainText("pve3 certificate not trusted and 2 more");
  await expect(row("edge")).toContainText("Upgrading to v1.37.1");

  // The default order puts what needs the owner first, then the running work, then the healthy.
  const needs = ["legacy", "payments", "staging"];
  const names = await page.locator("td.fleet-name a").allTextContents();
  expect(names.slice(0, needs.length).toSorted()).toEqual(needs);
  expect(names[needs.length]).toBe("edge");
});

test("payments shows a crash-looping pod, a slow etcd disk and a firing alert", async ({ page }) => {
  await page.goto("/clusters/clusters/payments/health");
  await expect(page.getByText("Degraded", { exact: true }).first()).toBeVisible();
  await needsAttention(page, {
    severity: "Error",
    what: "CrashLoopBackOff, 14 restarts",
    message: "back-off 5m0s restarting failed container",
    list: "Workloads",
  });
  await needsAttention(page, {
    severity: "Warning",
    what: "etcd disk slow",
    message: "etcd write-ahead log syncs take longer than 25 ms at the 99th percentile",
  });
  await needsAttention(page, {
    severity: "Warning",
    what: "pve2 clock off",
    message: "sign-ins fail when nodes differ by over 5 minutes",
  });
});

test("legacy shows an unsupported version, a pause and expiring certificates", async ({ page }) => {
  await page.goto("/clusters/clusters/legacy/health");
  await expect(page.getByText("Degraded", { exact: true }).first()).toBeVisible();
  await needsAttention(page, {
    severity: "Warning",
    what: "Kubernetes out of support",
    message: "Kubernetes 1.33 is older than 1.34",
  });
  const paused = page
    .getByRole("list", { name: "Needs attention" })
    .getByRole("listitem")
    .filter({ hasText: "Paused" });
  await expect(paused.first()).toContainText("replaces machines while the cluster is paused.");
  await expect(paused.getByRole("link", { name: "Resume" })).toBeVisible();
  await needsAttention(page, {
    severity: "Warning",
    what: "Certificates expire",
    message: "To renew them, resume the cluster.",
  });
});

test("staging shows a tainted worker, a skipped upgrade and a node that is not reachable", async ({ page }) => {
  await page.goto("/clusters/clusters/staging/health");
  await needsAttention(page, {
    severity: "Warning",
    what: "taints differ from pool Workers",
    message: "Not in the pool's taints: maintenance:NoSchedule.",
  });
  await needsAttention(page, {
    severity: "Warning",
    what: "Automatic upgrade waiting",
    message: "Removed APIs still in use: orders.example.com/v1beta1 invoices",
  });
  await needsAttention(page, {
    severity: "Error",
    what: "pve3 certificate not trusted",
    message: "Proxmox VE cannot verify its certificate.",
  });
  await expect(page.getByText("pvecm updatecerts --force")).toBeVisible();

  // Accepting the removed APIs is a change, which the demo refuses where the page shows it.
  await page.getByRole("button", { name: "Upgrade anyway" }).click();
  const ask = page.getByRole("dialog", { name: /^Upgrade to /u });
  await expectOff(ask.getByRole("button", { name: "Upgrade anyway" }));
});

test("edge shows an upgrade under way", async ({ page }) => {
  await page.goto("/clusters/clusters/edge/health");
  const progress = page.getByRole("region", { name: "Upgrade Kubernetes to v1.37.1 progress" });
  await expect(progress.getByText(/Replace workers: 0 of 2 replaced/u)).toBeVisible();
  await expect(page.getByRole("list", { name: "Needs attention" })).toHaveCount(0);
  await page.getByText("For support", { exact: true }).click();
  await expect(
    page
      .getByRole("row")
      .filter({ hasText: "TopologyReconciled" })
      .filter({ hasText: "Cluster is upgrading to v1.37.1+k3s1" }),
  ).toHaveCount(1);
});

test("web shows only the nodes it uses, not another cluster's node that is not reachable", async ({ page }) => {
  await page.goto("/clusters/clusters/web");
  await expect(page.getByText("1 control plane, 2 workers")).toBeVisible();
  await expect(page.getByText(/control-plane machines, so losing it/u)).toHaveCount(0);
  await expect(page.getByText("HTTP 596: certificate verify failed")).toHaveCount(0);
});

test("payments shows backups that are off and no etcd snapshot taken yet", async ({ page }) => {
  await page.goto("/clusters/clusters/payments/backups");
  await expect(page.getByText("Backups are off")).toBeVisible();
  await expect(page.getByText("None yet")).toBeVisible();
});

test("a cluster that does not exist says so", async ({ page, problems }) => {
  problems.allow("404 GET /api/clusters/clusters/nope");
  await page.goto("/clusters/clusters/nope");
  await expect(page.getByText("Cluster not found.")).toBeVisible();
  await expect(page.getByRole("link", { name: "All clusters" })).toBeVisible();
});

test("a change the demo refuses shows its reason and leaves the page usable", async ({ page, problems }) => {
  problems.allow("403 POST /api/clusters/clusters/web/backups");
  await page.goto("/clusters/clusters/web/backups");
  const post = sent(page, "POST", "/api/clusters/clusters/web/backups");
  await page.getByRole("button", { name: "Back up now" }).click();
  expect(await written(post)).toBeNull();
  await expect(page.getByText(refusal)).toBeVisible();
  await expect(page.getByRole("button", { name: "Back up now" })).toBeEnabled();
  await expect(page.getByRole("row", { name: /^13 Oct, 01:00 backup .*By the schedule/u })).toBeVisible();
});
