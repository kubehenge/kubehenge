import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";

import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { adminPath, adminViews } from "./admin-views";
import { App } from "./App";
import { fakeServer } from "./fake-server";

const serve = (appliance = true): void => {
  fakeServer({
    "GET /api/session": { body: { user: "root@pam", csrf: "c1" } },
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true } },
    "GET /api/appliance/upgrades": {
      body: { appliance, version: "0.1.0", available: [], settings: { policy: "off", hour: 3, timeZone: "UTC" } },
    },
  });
};

const open = (url: string, appliance = true): void => {
  window.history.replaceState(null, "", url);
  serve(appliance);
  render(<App />);
};

const pageList = async (): Promise<HTMLElement> => screen.findByRole("navigation", { name: "Administration pages" });

const goFiles = (dir: string): string[] =>
  readdirSync(dir, { recursive: true, encoding: "utf8" })
    .filter((name) => name.endsWith(".go") && !name.endsWith("_test.go"))
    .map((name) => path.join(dir, name));

const linksIn = (source: string): string[] =>
  [...source.matchAll(/"(?<link>\/administration[^"]*)"/gu)].map((m) => m.groups?.["link"] ?? "");

describe("the Administration pages", () => {
  it.each(adminViews.map((v) => [adminPath(v.path), v.label]))("opens %s and marks %s", async (url, label) => {
    open(url);
    const link = within(await pageList()).getByRole("link", { name: label });
    await waitFor(() => expect(link).toHaveAttribute("aria-current", "page"));
    expect(window.location.pathname).toBe(url);
  });

  it.each([
    ["/administration", "/administration/updates"],
    ["/administration/appliance", "/administration/updates"],
    ["/administration/management#identity-providers", "/administration/access#identity-providers"],
  ])("leads %s to %s", async (from, to) => {
    open(from);
    await waitFor(() => expect(`${window.location.pathname}${window.location.hash}`).toBe(to));
  });

  it("keeps Updates, whatever the upgrades read says", async () => {
    open("/administration", false);
    const link = within(await pageList()).getByRole("link", { name: "Updates" });
    await waitFor(() => expect(link).toHaveAttribute("aria-current", "page"));
    expect(window.location.pathname).toBe("/administration/updates");
  });

  it("says there are no settings to show, with the way on", async () => {
    open("/administration/network");
    await expect(screen.findByText("No saved settings")).resolves.toBeInTheDocument();
    await userEvent.setup().click(screen.getByRole("button", { name: "Set up" }));
    expect(window.location.pathname).toBe("/administration/management");
  });

  it("goes to a page picked in the narrow screen's select, grouped like the list", async () => {
    open("/administration/backups");
    const pick = await screen.findByRole("combobox", { name: "Administration page" });
    expect(pick).toHaveValue("backups");
    expect(
      within(pick)
        .getAllByRole("group")
        .map((g) => g.getAttribute("label")),
    ).toStrictEqual(["Platform", "People", "Operation", "More"]);
    await userEvent.setup().selectOptions(pick, "Network");
    expect(window.location.pathname).toBe("/administration/network");
  });

  it.each([
    ["dns", "network"],
    ["proxy", "network"],
    ["mirror", "network"],
    ["time zone", "network"],
    ["bridge", "proxmox"],
    ["storage", "proxmox"],
    ["vm id", "proxmox"],
    ["oidc", "access"],
    ["sso", "access"],
    ["headlamp", "access"],
    ["headlamp", "plugins"],
    ["namespace", "access"],
    ["site ca", "certificates"],
  ])("finds %s in the palette's words of %s", (word, page) => {
    expect(adminViews.find((v) => v.path === page)?.words).toContain(word);
  });

  it("opens a page from every Administration link of the server", () => {
    const pages = new Set<string>(adminViews.map((v) => adminPath(v.path)));
    const links = goFiles(path.join(import.meta.dirname, "../../pkg")).flatMap((name) =>
      linksIn(readFileSync(name, "utf8")),
    );
    expect(links.length).toBeGreaterThan(0);
    expect(links.filter((link) => !pages.has(link))).toStrictEqual([]);
  });
});
