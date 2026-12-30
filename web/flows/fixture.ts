import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { test as base, expect, type Locator, type Page, type Request } from "@playwright/test";

import { demoTime, startDemo } from "./demo.ts";

export { expect } from "@playwright/test";

const pins = readFileSync(`${process.cwd()}/../pkg/provisioner/releasepins.txt`, "utf8");

export function newestPin(distribution: "k3s" | "rke2"): string {
  const line = new RegExp(String.raw`^(?<version>v\S+\+${distribution}r?\d+) `, "gmu");
  return [...pins.matchAll(line)].at(-1)?.groups?.["version"] ?? "";
}

export const refusal = "The demo changes nothing. Install Kubehenge to manage clusters.";

export async function expectOff(button: Locator): Promise<void> {
  await expect(button).toHaveAttribute("aria-disabled", "true");
  await expect(button).toHaveAttribute("data-reason", "Not in the demo");
}

interface Problems {
  allow: (entry: string) => void;
}

const binary = process.env["KUBEHENGE_BIN"];
const firstErrorStatus = 400;

const pathOf = (r: Request): string => new URL(r.url()).pathname;

export const test = base.extend<{ problems: Problems }, { origin: string; demoOf: string }>({
  demoOf: ["shared", { option: true, scope: "worker" }],
  origin: [
    // eslint-disable-next-line no-empty-pattern -- Playwright reads the fixtures a function takes from its first parameter.
    async ({}, use) => {
      if (binary === undefined) {
        throw new Error("KUBEHENGE_BIN names no binary. `make ui-flows` builds one and runs the tests with it.");
      }
      const demo = await startDemo(resolve(binary));
      try {
        await use(demo.origin);
      } finally {
        demo.server.kill();
      }
    },
    { scope: "worker" },
  ],
  baseURL: async ({ origin }, use) => {
    await use(origin);
  },
  problems: [
    async ({ page }, use) => {
      const seen = new Set<string>();
      const allowed = new Set<string>();
      page.on("console", (m) => {
        if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) {
          seen.add(`console error: ${m.text()}`);
        }
      });
      page.on("pageerror", (e) => {
        seen.add(`page error: ${e.message}`);
      });
      page.on("requestfailed", (r) => {
        const error = r.failure()?.errorText ?? "";
        if (error !== "net::ERR_ABORTED") {
          seen.add(`failed ${r.method()} ${pathOf(r)}: ${error}`);
        }
      });
      page.on("response", (r) => {
        if (r.status() >= firstErrorStatus) {
          seen.add(`${r.status()} ${r.request().method()} ${pathOf(r.request())}`);
        }
      });
      await use({
        allow: (entry) => {
          allowed.add(entry);
        },
      });
      expect(
        [...seen].filter((s) => !allowed.has(s)),
        "what the page logged beyond what the test allowed",
      ).toEqual([]);
      expect(
        [...allowed].filter((a) => !seen.has(a)),
        "what the test allowed that the page never logged",
      ).toEqual([]);
    },
    { auto: true },
  ],
  page: async ({ page }, use) => {
    await page.clock.setFixedTime(new Date(demoTime));
    await use(page);
  },
});

export function sent(page: Page, method: string, path: string): Promise<Request> {
  return page.waitForRequest((r) => {
    const url = new URL(r.url());
    return r.method() === method && url.pathname + url.search === path;
  });
}

export async function written(request: Promise<Request>, { generation = false } = {}): Promise<unknown> {
  const sentRequest = await request;
  const headers = await sentRequest.allHeaders();
  expect(headers["x-kubehenge-csrf"], "the anti-forgery header").toMatch(/^\S+$/u);
  if (generation) {
    expect(headers["x-kubehenge-generation"], "the generation header").toMatch(/^\d+$/u);
  }
  const body: unknown = sentRequest.postDataJSON();
  return body;
}

export const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null;

export async function cluster(page: Page, name: string): Promise<Record<string, unknown> | undefined> {
  const res = await page.request.get("/api/clusters");
  expect(res.ok()).toBe(true);
  const body: unknown = await res.json();
  const all: unknown[] = Array.isArray(body) ? body : [];
  const found = all.find((c) => isRecord(c) && c["name"] === name);
  return isRecord(found) ? found : undefined;
}
