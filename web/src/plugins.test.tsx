import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { fakeServer, type Route } from "./fake-server";
import { Plugins } from "./Plugins";
import type { Plugin } from "./types";

const headlamp: Plugin = {
  name: "headlamp",
  title: "Headlamp",
  description: "Web dashboard for each cluster",
  state: "Up to date",
  tone: "ok",
  version: "1.0.0",
  clusters: [
    { cluster: "default/one", version: "1.0.0" },
    { cluster: "default/two", version: "0.9.0" },
  ],
  actions: ["hold"],
};

const reason = `install failed: ${"timed out waiting for the condition ".repeat(20)}`;

const stopped: Plugin = {
  ...headlamp,
  state: "Stopped on default/two",
  on: "default/two",
  tone: "error",
  stopped: [{ version: "1.1.0", cluster: "default/two", release: "headlamp", reason }],
  actions: ["retry"],
};

const answer = (plugin: Plugin, blocked?: string): Route => ({ body: { plugins: [plugin], blocked } });

const openDetails = async (): Promise<void> => {
  await userEvent.setup().click(await screen.findByRole("button", { name: "Details: Headlamp" }));
};

const show = (plugin: Plugin, blocked?: string): void => {
  fakeServer({ "GET /api/plugins": answer(plugin, blocked) });
  render(<Plugins />);
};

describe("plugins", () => {
  it("says what a waiting patch adds and saves the update setting", async () => {
    const note = "1.0.1 asks for the cluster role admin";
    const calls = fakeServer({
      "GET /api/plugins": answer({ ...headlamp, outside: true, updates: "ask", note }),
      "POST /api/plugins/headlamp/updates": { body: { message: "headlamp takes all patches" } },
    });
    render(<Plugins />);
    await expect(screen.findByText(note)).resolves.toBeInTheDocument();
    await openDetails();
    await userEvent.setup().selectOptions(screen.getByRole("combobox", { name: "Updates" }), "All patches");
    await waitFor(() => {
      expect(calls.map((c) => c.key)).toContain("POST /api/plugins/headlamp/updates");
    });
  });

  it("shows the version of every cluster", async () => {
    show(headlamp);
    await expect(screen.findByText("1.0.0, 0.9.0")).resolves.toBeInTheDocument();
    await openDetails();
    const table = screen.getByRole("table");
    expect(within(table).getByRole("row", { name: /two/u })).toHaveTextContent("0.9.0");
    expect(within(table).getByRole("link", { name: "two" })).toHaveAttribute("href", "/clusters/default/two");
    expect(screen.getByText("Index not read yet")).toBeInTheDocument();
  });

  it("shows where a version stopped and the release's whole error", async () => {
    show(stopped);
    await expect(screen.findByText("Stopped on two")).resolves.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "two" })).toHaveAttribute("href", "/clusters/default/two");
    expect(screen.getByText(reason.trim())).toBeInTheDocument();
  });

  it("names no cluster for a stop on one that cannot be seen", async () => {
    show({ ...stopped, state: "Stopped on another cluster", on: "another cluster" });
    await expect(screen.findByText("Stopped on another cluster")).resolves.toBeInTheDocument();
  });

  it("shows what the server answered to a button", async () => {
    fakeServer({
      "GET /api/plugins": answer(stopped),
      "POST /api/plugins/headlamp/retry": { body: { message: "trying headlamp 1.1.0 again" } },
    });
    render(<Plugins />);
    await userEvent.setup().click(await screen.findByRole("button", { name: "Retry: Headlamp" }));
    await expect(screen.findByText("Trying headlamp 1.1.0 again.")).resolves.toBeInTheDocument();
  });

  it("says that no cluster uses a plugin", async () => {
    show({ ...headlamp, clusters: [] });
    await expect(screen.findByText("1.0.0, no cluster uses it")).resolves.toBeInTheDocument();
    await openDetails();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("says once that the last index check failed, with the error behind details", async () => {
    fakeServer({
      "GET /api/plugins": { body: { plugins: [headlamp], index: { failed: true, error: "no such host" } } },
    });
    render(<Plugins />);
    await expect(screen.findByText("The last index check failed. Never read so far.")).resolves.toBeInTheDocument();
    expect(screen.getByText("no such host")).toBeInTheDocument();
  });

  it("shows everything to somebody without the right, with the buttons off and why", async () => {
    const calls = fakeServer({ "GET /api/plugins": answer(headlamp, "Needs Sys.Modify on /") });
    render(<Plugins />);
    const hold = await screen.findByRole("button", { name: "Stay on 1.0.0: Headlamp" });
    expect(hold).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("Needs Sys.Modify on /")).toBeInTheDocument();
    await userEvent.setup().click(hold);
    expect(calls.filter((c) => c.key.startsWith("POST"))).toStrictEqual([]);
  });

  it("holds a version and reads the list again", async () => {
    let plugin = headlamp;
    const calls = fakeServer({
      "GET /api/plugins": () => ({ body: { plugins: [plugin] } }),
      "POST /api/plugins/headlamp/hold": () => {
        plugin = { ...headlamp, state: "Staying on 1.0.0", actions: ["unhold"] };
        return { body: {} };
      },
    });
    render(<Plugins />);
    await userEvent.setup().click(await screen.findByRole("button", { name: "Stay on 1.0.0: Headlamp" }));
    await expect(screen.findByRole("button", { name: "Take new versions: Headlamp" })).resolves.toBeInTheDocument();
    expect(calls.map((c) => c.key)).toContain("POST /api/plugins/headlamp/hold");
  });

  it("follows a rollout while the page is open", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let plugin: Plugin = { ...headlamp, state: "Going to the others", tone: "running" };
    fakeServer({ "GET /api/plugins": () => ({ body: { plugins: [plugin] } }) });
    render(<Plugins />);
    await expect(screen.findByText("Going to the others")).resolves.toBeInTheDocument();
    plugin = headlamp;
    await act(() => vi.advanceTimersByTimeAsync(4000));
    await expect(screen.findByText("Up to date")).resolves.toBeInTheDocument();
    vi.useRealTimers();
  });

  it("opens for somebody who may not use Administration", async () => {
    window.history.replaceState(null, "", "/administration/plugins");
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
      "GET /api/setup": { body: { appliance: true, ready: true, allowed: false } },
      "GET /api/plugins": answer(headlamp, "Needs Sys.Modify on /"),
    });
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Headlamp" })).resolves.toBeInTheDocument();
    await waitFor(() => expect(window.location.pathname).toBe("/administration/plugins"));
  });
});
