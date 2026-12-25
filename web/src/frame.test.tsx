import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { fakeServer, type Route } from "./fake-server";
import { giveFocusBack } from "./focus";
import type { Cluster } from "./types";

const web: Cluster = {
  namespace: "clusters",
  name: "web",
  class: "kubehenge-rke2",
  distribution: "rke2",
  version: "v1.36.5+rke2r1",
  generation: 1,
  created: new Date(Date.now() - 3_600_000).toISOString(),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [{ type: "Available", status: "True", since: new Date(Date.now() - 3_000_000).toISOString() }],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [],
  variables: {},
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
  machines: [],
};

const routes = (extra: Record<string, Route> = {}): Record<string, Route> => ({
  "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
  "GET /api/setup": { body: { appliance: true, ready: true, allowed: true } },
  "GET /api/clusters": { body: [web] },
  "GET /api/clusters/clusters/web": { body: web },
  "GET /api/fleet/health": { body: [] },
  "GET /api/runs": {
    body: [{ id: "r1", kind: "upgrade", namespace: "clusters", cluster: "web", what: "Upgrade web", state: "running" }],
  },
  "GET /api/proxmox/nodes": { body: [] },
  ...extra,
});

const degraded = {
  answers: false,
  verdict: "Not answering",
  nodes: [],
  controllers: [],
  etcd: { healthy: 0, members: 0 },
};

const width = (narrow: boolean): { widen: () => void } => {
  const listeners = new Set<() => void>();
  let matches = narrow;
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() {
      return matches;
    },
    media: query,
    addEventListener: (_type: string, fn: () => void) => listeners.add(fn),
    removeEventListener: (_type: string, fn: () => void) => listeners.delete(fn),
  }));
  return {
    widen: () => {
      matches = false;
      act(() => {
        listeners.forEach((fn) => fn());
      });
    },
  };
};

describe("the runs sheet", () => {
  it("takes the page out of the tab order and the focus into the sheet while it covers the page", async () => {
    window.history.replaceState(null, "", "/");
    const viewport = width(true);
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    expect(screen.getByRole("main")).not.toHaveAttribute("inert");
    await user.click(toggle);
    expect(screen.getByRole("main")).toHaveAttribute("inert");
    expect(screen.getByRole("heading", { name: /^Runs/u })).toHaveFocus();
    viewport.widen();
    expect(screen.getByRole("main")).not.toHaveAttribute("inert");
    await user.click(toggle);
    expect(screen.getByRole("main")).not.toHaveAttribute("inert");
  });

  it("gives the focus back to the Running button when the sheet is hidden", async () => {
    window.history.replaceState(null, "", "/");
    width(true);
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    await user.click(toggle);
    await user.click(screen.getByRole("button", { name: "Hide runs" }));
    expect(screen.getByRole("main")).not.toHaveAttribute("inert");
    expect(toggle).toHaveFocus();
  });
});

describe("the shell", () => {
  it("folds the runs away at first and keeps the choice across a reload", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    const first = render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    expect(screen.queryByRole("complementary", { name: "Runs" })).not.toBeInTheDocument();
    await user.click(toggle);
    expect(screen.getByRole("complementary", { name: "Runs" })).toBeInTheDocument();
    first.unmount();

    render(<App />);
    await expect(screen.findByRole("complementary", { name: "Runs" })).resolves.toBeInTheDocument();
    await user.click(
      within(screen.getByRole("complementary", { name: "Runs" })).getByRole("button", { name: "Hide runs" }),
    );
    expect(localStorage.getItem("kubehenge-runs")).toBe("folded");
  });

  it("names the control that hides the runs, in text", async () => {
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: /^Running/u }));
    const panel = screen.getByRole("complementary", { name: "Runs" });
    expect(within(panel).getByRole("button", { name: "Hide runs" })).toHaveTextContent("Hide");
  });

  it("folds the runs on Escape and gives the focus back to the Running button", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    await user.click(toggle);
    expect(screen.getByRole("complementary", { name: "Runs" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("complementary", { name: "Runs" })).not.toBeInTheDocument();
    expect(toggle).toHaveFocus();
  });

  it("shows the management cluster's state and its fault above the fleet", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes({ "GET /api/setup/health": { body: degraded } }));
    render(<App />);
    const mark = await screen.findByRole("link", { name: "Management Not answering" });
    expect(mark).toHaveAttribute("href", expect.stringContaining("management"));
    await expect(screen.findByText("Management cluster not answering")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /^Management cluster/u })).not.toBeInTheDocument();
  });

  it("shows each fault on one line, three at most, with its steps behind Fix", async () => {
    window.history.replaceState(null, "", "/");
    const tokens = ["a", "b", "c", "d", "e"].map((n) => ({ name: n, problem: "Refused", message: "No access." }));
    fakeServer(
      routes({
        "GET /api/setup/health": {
          body: { answers: true, verdict: "Degraded", nodes: [], controllers: [], proxmox: { ok: true, tokens } },
        },
      }),
    );
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const list = await screen.findByRole("list", { name: "Problems" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(4);
    expect(
      within(list).queryByText("Create the token again in Proxmox VE, then give it to Kubehenge."),
    ).not.toBeInTheDocument();
    for (const b of within(list)
      .getAllByRole("button", { name: /^Fix\b/u })
      .slice(0, 1)) {
      fireEvent.click(b);
    }
    expect(
      within(list).getByText("Create the token again in Proxmox VE, then give it to Kubehenge."),
    ).toBeInTheDocument();
    await user.click(within(list).getByRole("button", { name: "2 more" }));
    expect(within(list).getAllByRole("button", { name: /^(?:Fix|Close)\b/u })).toHaveLength(5);
  });
});

describe("the runs where the user is", () => {
  const apply = {
    id: "management-cluster",
    kind: "management-cluster",
    what: "Apply management cluster",
    state: "running",
    phase: "Apply, 2 of 5",
    started: new Date(Date.now() - 90_000).toISOString(),
    steps: [
      { name: "Prepare", state: "done" },
      { name: "Plan", state: "done" },
      { name: "Apply", state: "running", detail: "2 of 5" },
      { name: "Finish", state: "waiting" },
    ],
  };

  it("names the run, its phase and its clock in the top bar", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes({ "GET /api/runs": { body: [apply] } }));
    render(<App />);
    const toggle = await screen.findByRole("button", { name: /^Running/u });
    await waitFor(() => expect(toggle).toHaveTextContent(/^Running 1.*1 min/u));
  });

  it("shows how far it is and the first error on the page the run belongs to", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    const failed = {
      id: "r9",
      kind: "restore",
      namespace: "clusters",
      cluster: "web",
      what: "Restore web",
      state: "failed",
      error: "No backup found",
      steps: [
        { name: "Fetch", state: "done" },
        { name: "Restore", state: "failed" },
      ],
    };
    fakeServer(routes({ "GET /api/runs": { body: [failed] } }));
    render(<App />);
    const block = await screen.findByRole("region", { name: "Restore web progress" });
    expect(within(block).getByText("No backup found")).toBeInTheDocument();
    expect(within(block).getByText(/1 of 2 steps done/u)).toBeInTheDocument();
    expect(within(block).getByRole("link", { name: "Open run" })).toHaveAttribute("href", "/runs/r9");
  });
});

describe("the fleet list", () => {
  it("filters by the words its rows show", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const filter = await screen.findByLabelText("Name, state, node");
    await within(await screen.findByRole("main")).findByText("web");
    await user.type(filter, "unknown");
    expect(within(screen.getByRole("main")).getByText("web")).toBeInTheDocument();
    await user.clear(filter);
    await user.type(filter, "degraded");
    await waitFor(() => expect(within(screen.getByRole("main")).queryByText("web")).not.toBeInTheDocument());
  });

  it("shows Paused as a badge, so a match on it can be seen", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes({ "GET /api/clusters": { body: [{ ...web, paused: true }] } }));
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.type(await screen.findByLabelText("Name, state, node"), "paused");
    expect(within(await screen.findByRole("table")).getByText("Paused")).toBeInTheDocument();
  });
});

const on = (n: string, hosts: string[]): Cluster => ({ ...web, name: n, hosts });

describe("the fleet's backup column", () => {
  it("warns of a cluster without backups, in words and an icon", async () => {
    window.history.replaceState(null, "", "/clusters");
    fakeServer(routes({ "GET /api/clusters": { body: [{ ...web, variables: {} }] } }));
    render(<App />);
    const word = await within(await screen.findByRole("table")).findByText("No backups");
    expect(word).toHaveClass("status", "status-warning");
  });
});

describe("the fleet hosts", () => {
  it("shows each cluster's hosts and filters by them", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(
      routes({
        "GET /api/clusters": { body: [on("web", ["pve1", "pve2", "pve3", "pve4"]), on("db", ["pve1", "pve2"])] },
      }),
    );
    const user = userEvent.setup({ delay: null });
    render(<App />);
    const table = await screen.findByRole("table");
    expect(within(table).getByText("pve1, pve2, pve3")).toBeInTheDocument();
    await user.click(within(table).getByRole("button", { name: "+1" }));
    expect(within(table).getByText("pve1, pve2, pve3, pve4")).toBeInTheDocument();
    await user.click(within(table).getByRole("button", { name: "Less" }));
    await user.type(screen.getByLabelText("Name, state, node"), "pve4");
    await waitFor(() => expect(within(table).queryByText("db")).not.toBeInTheDocument());
    expect(within(table).getByText("pve4, pve1, pve2")).toBeInTheDocument();
  });
});

describe("the cluster header", () => {
  it("keeps one primary action and puts the rest in a menu with the downloads grouped", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("button", { name: "Upgrade" });
    expect(screen.getByRole("button", { name: "Scale" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Delete" }).closest("[popover]")).not.toBeNull();
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const download = screen.getByRole("group", { name: "Download" });
    expect(within(download).getByRole("button", { name: "Support bundle" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Delete" })).toBeInTheDocument();
  });
});

// menuOf is the menu that follows the button which opens it.
function menuOf(button: HTMLElement): HTMLElement {
  const menu = button.nextElementSibling;
  if (!(menu instanceof HTMLElement)) {
    throw new TypeError("the menu follows its button");
  }
  return menu;
}

describe("the keyboard and the addresses", () => {
  it("offers a skip link, and leads a guessed address to its page", async () => {
    window.history.replaceState(null, "", "/login");
    fakeServer(routes());
    render(<App />);
    await expect(screen.findByRole("link", { name: "Skip to content" })).resolves.toHaveAttribute("href", "#content");
    await within(await screen.findByRole("main")).findByText("web");
    expect(screen.queryByText("No such page")).not.toBeInTheDocument();
  });

  it("finds an action by its everyday word and walks a menu with the arrow keys", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("button", { name: "Upgrade" });
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const first = screen.getByRole("button", { name: "Support bundle" });
    act(() => first.focus());
    await user.keyboard("{ArrowDown}");
    expect(first).not.toHaveFocus();
    await user.keyboard("{Escape}");
    await user.keyboard("{Control>}k{/Control}");
    await user.type(await screen.findByRole("combobox", { name: "Go to or run" }), "new");
    expect(within(screen.getByRole("listbox", { name: "Matches" })).getByText("Create cluster")).toBeInTheDocument();
  });

  it("opens a menu from its button with Down or Up and closes it when the focus leaves", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("button", { name: "Upgrade" });
    // The page can show an earlier read of the cluster first, whose menu has no item to go to.
    const firstItem = (): HTMLElement | undefined => {
      const shownMenu = menuOf(screen.getByRole("button", { name: "More actions" }));
      return within(shownMenu).getAllByRole("button")[0];
    };
    await waitFor(() => expect(firstItem()).toBeEnabled());
    const more = screen.getByRole("button", { name: "More actions" });
    const menu = menuOf(more);
    // The test browser has no popovers, so this one keeps the state that a real one has.
    let shown = false;
    menu.showPopover = () => {
      shown = true;
    };
    menu.hidePopover = () => {
      shown = false;
    };
    Object.defineProperty(menu, "matches", { value: () => shown });
    const items = within(menu).getAllByRole("button");
    const last = items.length - 1;
    act(() => more.focus());
    await user.keyboard("{ArrowDown}");
    expect({ shown }).toStrictEqual({ shown: true });
    expect(items[0]).toHaveFocus();
    await user.keyboard("{End}");
    expect(items[last]).toHaveFocus();
    await user.keyboard("{Home}");
    expect(items[0]).toHaveFocus();
    act(() => screen.getByRole("link", { name: "Skip to content" }).focus());
    expect({ shown }).toStrictEqual({ shown: false });
    act(() => more.focus());
    await user.keyboard("{ArrowUp}");
    expect(items[last]).toHaveFocus();
  });

  it("finds documentation, renewing and signing out by the word a user types", async () => {
    window.history.replaceState(null, "", "/");
    fakeServer(routes());
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await screen.findByRole("main");
    await user.keyboard("{Control>}k{/Control}");
    const box = await screen.findByRole("combobox", { name: "Go to or run" });
    const list = screen.getByRole("listbox", { name: "Matches" });
    for (const [word, found] of [
      ["docs", "Open documentation"],
      ["renew", "Administration: Certificates"],
      ["rotate", "Administration: Management cluster"],
      ["logout", "Sign out"],
    ] as const) {
      // oxlint-disable-next-line no-await-in-loop -- each word is typed after the last
      await user.clear(box);
      // oxlint-disable-next-line no-await-in-loop -- each word is typed after the last
      await user.type(box, word);
      expect(within(list).getByText(found)).toBeInTheDocument();
    }
  });

  it("closes a dialog before it gives the focus back, since a modal dialog keeps the page unfocusable", () => {
    const opener = document.createElement("button");
    document.body.append(opener);
    const dialog = document.createElement("dialog");
    document.body.append(dialog);
    dialog.show();
    const seen: boolean[] = [];
    opener.addEventListener("focus", () => {
      seen.push(dialog.open);
    });
    giveFocusBack(opener, dialog);
    expect(seen).toStrictEqual([false]);
    expect(opener).toHaveFocus();
    opener.remove();
    dialog.remove();
  });

  it("moves the focus to the content when the control that opened a dialog is gone", async () => {
    const main = document.createElement("main");
    main.tabIndex = -1;
    const opener = document.createElement("button");
    document.body.append(main, opener);
    opener.focus();
    giveFocusBack(opener);
    opener.remove();
    await waitFor(() => {
      expect(main).toHaveFocus();
    });
    main.remove();
  });

  it("gives an unknown address a page of its own, with the way to the clusters", async () => {
    window.history.replaceState(null, "", "/nope");
    fakeServer(routes());
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Page not found" })).resolves.toBeInTheDocument();
    expect(screen.getByText("/nope")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Go to clusters" })).toHaveAttribute("href", "/");
  });
});
