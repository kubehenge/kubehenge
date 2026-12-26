/* eslint-disable -- one self-contained function that runs inside the page, written for the browser and read like a script, not like the app's code. */
// The layout check: every view the demo offers, at the widths people use, must have no control over
// another control or over text, no content cut off at the side and no sideways scrolling. A view is
// opened, then each button in it is pressed to open its menu, dialog or section, and what shows is
// checked too. Screenshots were not enough: a button over a paragraph looks fine in a small demo.
import { type Page } from "@playwright/test";

import { expect, test as flow } from "./fixture.ts";
import { type Finding, inspectPage } from "./layout-scan.ts";

const widths = [1024, 1280, 1440, 1920, 2560];
const height = 900;
// The longest view at one width takes under a minute: a hang fails in two.
const testTimeout = 120_000;

// Pressing every button makes the demo refuse the changes and some reads fail, which the other flows
// check. This one reads layout only.
const test = flow.extend({
  // eslint-disable-next-line no-empty-pattern -- Playwright reads the fixtures a function takes from its first parameter.
  problems: async ({}, use) => {
    await use({ allow: () => undefined });
  },
});

test.use({ colorScheme: "light", demoOf: "layout" });

// A release as long as a real one, which the demo's own short names never are.
const installed = "0.5.10";
const newest = "0.12.10";
const older = "0.12.9";
const steps = ["Check", "Download", "Verify", "Install", "Restart"];
const upgrades = {
  version: installed,
  available: [older, newest],
  checked: "2026-10-13T08:55:00Z",
  steps,
  settings: { policy: "minor", hour: 3, timeZone: "Europe/Zurich" },
  management: { possible: true, on: true, by: "root@pam", since: "2026-10-01T08:00:00Z", user: "kubehenge@pve" },
};
const longError =
  "verifying the release signature: no key of the release keys signed kubehenge-" +
  newest +
  "-linux-amd64.tar.gz; rolled back to " +
  installed;
const applianceStates: Record<string, unknown> = {
  "an upgrade available": upgrades,
  "an upgrade running": {
    ...upgrades,
    status: { state: "updating", from: installed, to: newest, time: "2026-10-13T08:58:00Z", step: "Install" },
  },
  "an upgrade failed": {
    ...upgrades,
    available: [newest],
    status: {
      state: "failed",
      from: installed,
      to: newest,
      time: "2026-10-13T08:58:00Z",
      step: "Verify",
      error: longError,
      rolledBack: true,
    },
  },
  "the management cluster following with a fault": {
    ...upgrades,
    management: {
      possible: true,
      on: true,
      by: "root@pam",
      since: "2026-10-01T08:00:00Z",
      user: "kubehenge-automatic-upgrades@pve",
      keyLost: true,
      failed: "applying the management cluster: " + longError,
      imageStorage: "ceph-erasure-coded-nvme-pool-01",
    },
  },
  "automatic upgrades off": { ...upgrades, settings: { ...upgrades.settings, policy: "off" }, management: undefined },
  "up to date": {
    ...upgrades,
    version: newest,
    available: [],
    status: { state: "succeeded", from: installed, time: "2026-10-12T03:00:00Z" },
  },
  "a failed release check": { ...upgrades, available: [], error: longError },
};

interface Context {
  label: string;
  open: () => Promise<void>;
}

// settle waits for the page to have its data and for the layout to stop moving.
async function settle(page: Page): Promise<void> {
  await expect(page.locator(".skeleton, .loading")).toHaveCount(0);
  await page.evaluate(async () => document.fonts.ready);
  await page.waitForTimeout(100);
}

// layout adds a view to check. Each view is one test for each width, so that each is short, CI shares
// them out across runners and a fault ends its own test and no other. They are defined width by width
// at the end of the file, so that the runners' shares, which Playwright cuts from the list in order,
// each hold some of every width and every view.
const views: { title: string; body: (page: Page, width: number) => Promise<void> }[] = [];
function layout(title: string, body: (page: Page, width: number) => Promise<void>): void {
  views.push({ title, body });
}

const key = (f: Finding): string => [f.kind, f.a, f.b ?? ""].join(" | ");
const show = (f: Finding): string =>
  `${f.kind}: ${f.a}${f.b === undefined ? "" : `\n      and ${f.b}`}${f.detail === undefined ? "" : ` (${f.detail})`}`;

// inspect opens the view at the width, checks it and then every menu, dialog and drawer its buttons
// open, and returns what it found.
async function inspect(page: Page, contexts: Context[], width: number): Promise<string[]> {
  const report: string[] = [];
  await page.setViewportSize({ width, height });
  for (const context of contexts) {
    await context.open();
    const found = new Map<string, Finding>();
    let from = 0;
    for (let again = true; again;) {
      const pass = await page.evaluate(inspectPage, { press: true, from });
      for (const f of [...pass.base, ...pass.opened]) {
        found.set(key(f), f);
      }
      again = pass.next !== undefined;
      from = pass.next ?? 0;
      if (again) {
        await context.open();
      }
    }
    for (const f of found.values()) {
      report.push(`${context.label} at ${width}px, ${show(f)}`);
    }
  }
  return report;
}

const at = (page: Page, label: string, path: string, before?: () => Promise<void>): Context => ({
  label,
  open: async () => {
    await before?.();
    await page.goto(path);
    await settle(page);
  },
});

async function demoClusters(page: Page): Promise<{ namespace: string; name: string }[]> {
  const res = await page.request.get("/api/clusters");
  const all = (await res.json()) as { namespace: string; name: string }[];
  expect(all.length).toBeGreaterThan(0);
  return all;
}

const clusterTabs = ["", "health", "machines", "backups", "options", "activity"];
for (const tab of clusterTabs) {
  layout(`layout of a cluster's ${tab === "" ? "summary" : tab}`, async (page, width) => {
    const contexts = (await demoClusters(page)).map((c) =>
      at(
        page,
        `cluster ${c.name} ${tab === "" ? "summary" : tab}`,
        `/clusters/${c.namespace}/${c.name}${tab === "" ? "" : "/" + tab}`,
      ),
    );
    expect(await inspect(page, contexts, width), "what overlaps or is cut off").toEqual([]);
  });
}

layout("layout of a cluster's header with a failed action", async (page, width) => {
  const context = at(page, "cluster legacy with a failed resume", "/clusters/clusters/legacy");
  const open = context.open;
  context.open = async () => {
    await open();
    await page.getByRole("button", { name: "Resume", exact: true }).click();
    await expect(page.getByText("Resume legacy failed")).toBeVisible();
  };
  expect(await inspect(page, [context], width), "what overlaps or is cut off").toEqual([]);
});

layout("layout of the fleet, the run, the sign-in and a missing page", async (page, width) => {
  const contexts = [
    at(page, "the fleet", "/"),
    at(page, "a run", "/runs/change/clusters/edge"),
    at(page, "a page that does not exist", "/no/such/page"),
    {
      label: "the sign-in",
      open: async () => {
        await page.goto("/");
        await settle(page);
        await page.getByRole("button", { name: /^Account/u }).click();
        await page.getByRole("button", { name: "Sign out" }).click();
        await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible();
      },
    },
  ];
  expect(await inspect(page, contexts, width), "what overlaps or is cut off").toEqual([]);
});

for (const [label, path] of [
  ["management", "/administration/management"],
  ["backups", "/administration/backups"],
  ["templates", "/administration/templates"],
  ["certificates", "/administration/certificates"],
  ["notifications", "/administration/notifications"],
  ["activity", "/administration/activity"],
  ["API tokens", "/administration/tokens"],
  ["the appliance outside the appliance", "/administration"],
] as const) {
  layout(`layout of administration ${label}`, async (page, width) => {
    expect(
      await inspect(page, [at(page, `administration ${label}`, path)], width),
      "what overlaps or is cut off",
    ).toEqual([]);
  });
}

for (const [label, path] of [
  ["assistants", "/assistants"],
  ["approvals", "/approvals"],
] as const) {
  layout(`layout of ${label}`, async (page, width) => {
    expect(await inspect(page, [at(page, label, path)], width), "what overlaps or is cut off").toEqual([]);
  });
}

layout("layout of the appliance's upgrades", async (page, width) => {
  const contexts = Object.entries(applianceStates).map(([label, body]): Context => ({
    label: `the appliance with ${label}`,
    open: async () => {
      await page.unrouteAll();
      await page.route("**/api/appliance/upgrades", async (route) => {
        if (route.request().method() === "GET") {
          await route.fulfill({ json: body });
        } else {
          await route.continue();
        }
      });
      await page.goto("/administration");
      await settle(page);
    },
  }));
  expect(await inspect(page, contexts, width), "what overlaps or is cut off").toEqual([]);
});

// The steps of a stepped page, one after the other, by their buttons in the Steps navigation.
async function stepContexts(page: Page, label: string, path: string, prepare: () => Promise<void>): Promise<Context[]> {
  await page.goto(path);
  await settle(page);
  const names = await page.getByRole("navigation", { name: "Steps" }).getByRole("button").allInnerTexts();
  expect(names.length, `${label}'s steps`).toBeGreaterThan(1);
  return names.map((name) => ({
    label: `${label}, step ${name.replace(/\s+/gu, " ").trim()}`,
    open: async () => {
      await page.goto(path);
      await settle(page);
      await prepare();
      await page.getByRole("navigation", { name: "Steps" }).getByRole("button", { name, exact: true }).click();
      await page.waitForTimeout(150);
    },
  }));
}

layout("layout of the cluster wizard's steps", async (page, width) => {
  const contexts = await stepContexts(page, "the cluster wizard", "/clusters/new", async () => {
    await page.getByLabel("Start from").selectOption({ label: "ci" });
    await page.getByLabel("Name", { exact: true }).fill("fresh-cluster-with-a-long-name");
  });
  expect(await inspect(page, contexts, width), "what overlaps or is cut off").toEqual([]);
});

layout("layout of the first set-up's steps", async (page, width) => {
  const stub = async (): Promise<void> => {
    await page.unrouteAll();
    await page.route("**/api/setup", async (route) => {
      if (route.request().method() === "GET") {
        await route.fulfill({ json: { appliance: true, ready: false, allowed: true } });
      } else {
        await route.continue();
      }
    });
  };
  await stub();
  const contexts = (await stepContexts(page, "the first set-up", "/", async () => undefined)).map((c) => ({
    ...c,
    open: async () => {
      await stub();
      await c.open();
    },
  }));
  expect(await inspect(page, contexts, width), "what overlaps or is cut off").toEqual([]);
});

for (const width of widths) {
  for (const { title, body } of views) {
    test(`${title} at ${width}px`, async ({ page }) => {
      test.setTimeout(testTimeout);
      await body(page, width);
    });
  }
}
