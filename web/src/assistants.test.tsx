import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { assistantActions, type Assistants, type ConsentRequest, type Grant } from "./assistants-api";
import { actions, grant, listing } from "./assistants-fixtures";
import { fakeServer, type Call, type Route } from "./fake-server";
import type { Cluster } from "./types";

const signedIn = {
  "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
  "GET /api/setup": { body: { appliance: false, ready: true, allowed: false } },
  "GET /api/clusters": { body: [] },
};

const assistants = (list: Partial<Assistants> = {}): Record<string, Route> => ({
  ...signedIn,
  "GET /api/assistants": { body: { ...listing, ...list } },
  "GET /api/assistants/actions": { body: actions },
});

const { fingerprint: _served, ...unpinned } = listing;

const served = listing.fingerprint ?? "";

const show = (path: string, routes: Record<string, Route>): { user: UserEvent; calls: Call[] } => {
  const calls = fakeServer(routes);
  window.history.replaceState(null, "", path);
  render(<App />);
  return { user: userEvent.setup(), calls };
};

const cluster: Cluster = {
  namespace: "default",
  name: "web",
  class: "kubehenge-rke2",
  distribution: "rke2",
  version: "v1.36.5+rke2r1",
  generation: 1,
  created: "2026-01-01T00:00:00Z",
  createdBy: "dev@pve",
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  endpoint: "10.0.0.20:6443",
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: {},
  pool: "/pool/kubehenge/default.web",
  allowed: { change: true, kubeconfig: false },
  machines: [],
};

// keyForm opens the form that makes a key for a computer without a browser.
const keyForm = async (user: UserEvent): Promise<HTMLElement> => {
  await user.click(await screen.findByRole("button", { name: "New API key…" }));
  return screen.findByRole("dialog", { name: "New API key" });
};

const prompt = async (): Promise<string> => {
  const shown = await screen.findByText(/^Connect yourself to Kubehenge at/u);
  return shown.textContent;
};

const fill = async (user: UserEvent, dialog: HTMLElement, choice: RegExp): Promise<void> => {
  await user.clear(within(dialog).getByRole("textbox", { name: "Name" }));
  await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "laptop");
  await user.click(within(dialog).getByRole("radio", { name: choice }));
};

const openActions = async (user: UserEvent, dialog: HTMLElement, category: string): Promise<void> => {
  await user.click(within(dialog).getByRole("button", { name: `${category} actions` }));
};

const button = (scope: HTMLElement, name: string): HTMLElement => within(scope).getByRole("button", { name });

describe("the pages for assistants", () => {
  it.each([
    ["/assistants", "Assistants", "No assistants yet"],
    ["/approvals", "Approvals", "Nothing to approve"],
  ])("shows %s with a link to the approvals", async (path, heading, empty) => {
    fakeServer({ ...assistants(), "GET /api/assistants": { body: listing } });
    window.history.replaceState(null, "", path);
    render(<App />);
    await expect(screen.findByRole("heading", { name: heading })).resolves.toBeInTheDocument();
    await expect(screen.findByText(empty)).resolves.toBeInTheDocument();
    await expect(screen.findByRole("link", { name: "Approvals" })).resolves.toBeInTheDocument();
  });

  it("links the assistants in the account menu", async () => {
    show("/", assistants());
    await expect(screen.findByRole("link", { name: "Assistants", hidden: true })).resolves.toHaveAttribute(
      "href",
      "/assistants",
    );
  });

  it("links no assistants during setup", async () => {
    show("/", {
      ...assistants(),
      "GET /api/setup": {
        body: { appliance: true, ready: false, allowed: true },
      },
    });
    await expect(screen.findByRole("button", { name: "Account, dev@pve" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Assistants", hidden: true })).not.toBeInTheDocument();
  });
});

describe("the assistants' actions route", () => {
  it("reads the actions and choices", async () => {
    const body = { categories: [], choices: [] };
    fakeServer({ "GET /api/assistants/actions": { body } });
    await expect(assistantActions()).resolves.toStrictEqual(body);
  });

  it("asks to sign in again on a lost session, as every page does", async () => {
    fakeServer({
      ...signedIn,
      "GET /api/assistants/actions": {
        status: 401,
        body: { error: "not signed in" },
      },
    });
    window.history.replaceState(null, "", "/assistants");
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Assistants" })).resolves.toBeInTheDocument();
    await expect(assistantActions()).rejects.toThrow("not signed in");
    await expect(screen.findByRole("dialog", { name: "Sign in" })).resolves.toBeInTheDocument();
  });
});

describe("connecting an assistant", () => {
  it("copies one prompt with the served fingerprint and the running version", async () => {
    const { user } = show("/assistants", assistants());
    await user.click(await screen.findByRole("button", { name: "Copy prompt" }));
    await expect(navigator.clipboard.readText()).resolves.toBe(
      [
        "Connect yourself to Kubehenge at https://kubehenge.example.",
        "Download kubehenge-cli 0.9.0 for this computer from https://github.com/kubehenge/kubehenge/releases/tag/v0.9.0 and check it against the release's checksums.",
        `Run \`kubehenge mcp connect https://kubehenge.example --fingerprint ${served} --client "<your name>"\`.`,
        'Then add `kubehenge mcp https://kubehenge.example --client "<your name>"` as an MCP server named kubehenge for all my projects.',
        "If you need a restart to see it, tell me.",
      ].join(" "),
    );
  });

  it("leaves the fingerprint out behind a proxy", async () => {
    show("/assistants", { ...assistants(), "GET /api/assistants": { body: unpinned } });
    await expect(prompt()).resolves.not.toContain("--fingerprint");
  });

  it.each([
    [true, 0],
    [false, 1],
  ])("offers the web address only for a public certificate, private CA %s", async (privateCA, shown) => {
    show("/assistants", assistants({ privateCA }));
    await screen.findByRole("button", { name: "Copy prompt" });
    expect(screen.queryAllByText("https://kubehenge.example/mcp")).toHaveLength(shown);
    expect(screen.getByRole("link", { name: "Download the .mcpb bundle" })).toHaveAttribute(
      "href",
      "https://github.com/kubehenge/kubehenge/releases/tag/v0.9.0",
    );
  });

  it("opens the prompt from a button once something is connected", async () => {
    const { user } = show("/assistants", assistants({ grants: [grant] }));
    const open = await screen.findByRole("button", { name: "Connect an assistant" });
    expect(screen.queryByRole("button", { name: "Copy prompt" })).not.toBeInTheDocument();
    await user.click(open);
    expect(screen.getByRole("button", { name: "Copy prompt" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("button", { name: "Copy prompt" })).not.toBeInTheDocument();
  });

  it("offers a key alone while browser sign-in is off, and says why", async () => {
    show("/assistants", assistants({ oauth: false, why: "Browser sign-in is off" }));
    await expect(screen.findByRole("button", { name: "New API key…" })).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Copy prompt" })).not.toBeInTheDocument();
    expect(screen.getByText("Browser sign-in is off")).toBeInTheDocument();
  });

  it("starts a key with Ask me first chosen", async () => {
    const { user } = show("/assistants", assistants());
    const dialog = await keyForm(user);
    expect(within(dialog).getByRole("radio", { name: /^Ask me first\s*Recommended$/u })).toBeChecked();
    expect(within(dialog).getByRole("radio", { name: /^Ask me first/u })).toHaveAccessibleDescription(
      "Asks before every change",
    );
  });

  it("says what still keeps the key from being made", async () => {
    const { user, calls } = show("/assistants", assistants());
    const dialog = await keyForm(user);
    await user.clear(within(dialog).getByRole("textbox", { name: "Name" }));
    expect(button(dialog, "Create key")).toHaveAttribute("data-reason", "Enter a name");
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "laptop");
    await user.clear(within(dialog).getByRole("textbox", { name: "Name" }));
    await user.click(button(dialog, "Create key"));
    expect(calls.map((c) => c.key)).not.toContain("POST /api/assistants");
  });

  it("shows Custom once a switch is changed, and warns only for what is on", async () => {
    const { user } = show("/assistants", assistants());
    const dialog = await keyForm(user);
    await user.click(within(dialog).getByRole("radio", { name: "Look only" }));
    expect(within(dialog).queryByRole("radio", { name: "Custom" })).not.toBeInTheDocument();
    expect(within(dialog).getByText("Logs can hold passwords and planted instructions")).toBeInTheDocument();
    expect(dialog).not.toHaveTextContent("It keeps working after you stop or remove the assistant.");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Secrets" }), "on");
    expect(dialog).toHaveTextContent("It keeps working after you stop or remove the assistant.");
    await openActions(user, dialog, "Care");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Reboot a node" }), "allowed");
    expect(within(dialog).getByRole("radio", { name: "Custom" })).toBeChecked();
    expect(within(dialog).getByRole("combobox", { name: "Care" })).toHaveValue("");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Care" }), "approval");
    expect(within(dialog).getByRole("combobox", { name: "Silence alerts" })).toHaveValue("approval");
  });

  it.each([
    ["direct", listing, ` --fingerprint ${served}`],
    ["behind a proxy", unpinned, ""],
  ])("makes a key, shows it once and the command, %s", async (_, list, pin) => {
    const { user, calls } = show("/assistants", {
      ...signedIn,
      "GET /api/assistants": { body: list },
      "GET /api/assistants/actions": { body: actions },
      "POST /api/assistants": { body: { grant, key: "khk_secret" } },
    });
    const dialog = await keyForm(user);
    await fill(user, dialog, /^Ask me first/u);
    await user.click(button(dialog, "Create key"));
    await expect(within(dialog).findByText("khk_secret")).resolves.toBeInTheDocument();
    expect(
      within(dialog).getByText(`kubehenge mcp https://kubehenge.example --key-file ~/.kubehenge-key${pin}`),
    ).toBeInTheDocument();
    expect(button(dialog, "Done")).toBeInTheDocument();
    expect(calls.find((c) => c.key === "POST /api/assistants")?.body).toMatchObject({
      name: "laptop",
      switches: {
        get_logs: "on",
        get_kubeconfig: "off",
        reboot_node: "approval",
        delete_cluster: "approval",
      },
    });
  });

  it("asks before it closes over a key not yet copied", async () => {
    const { user } = show("/assistants", {
      ...assistants(),
      "POST /api/assistants": { body: { grant, key: "khk_secret" } },
    });
    const dialog = await keyForm(user);
    await fill(user, dialog, /^Look only/u);
    await user.click(button(dialog, "Create key"));
    await expect(within(dialog).findByText("khk_secret")).resolves.toBeInTheDocument();
    await user.click(button(dialog, "Close"));
    expect(dialog).toHaveTextContent("The key is not copied");
    await user.click(button(dialog, "Keep open"));
    expect(dialog).toHaveTextContent("khk_secret");
    await user.click(button(dialog, "Done"));
    await user.click(button(dialog, "Close anyway"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("closes without asking once the key is copied", async () => {
    const { user } = show("/assistants", {
      ...assistants(),
      "POST /api/assistants": { body: { grant, key: "khk_secret" } },
    });
    const dialog = await keyForm(user);
    await fill(user, dialog, /^Look only/u);
    await user.click(button(dialog, "Create key"));
    await user.click(await within(dialog).findByRole("button", { name: "Copy key" }));
    await expect(within(dialog).findByRole("button", { name: "Copied" })).resolves.toBeInTheDocument();
    await user.click(button(dialog, "Done"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("asks for a tick before it allows a guarded action", async () => {
    const { user } = show("/assistants", assistants());
    const dialog = await keyForm(user);
    await fill(user, dialog, /^Full control/u);
    expect(dialog).toHaveTextContent("We strongly recommend that you do not use this.");
    expect(button(dialog, "Create key")).toHaveAttribute("data-reason", "Tick the full control box");
    await user.click(within(dialog).getByRole("checkbox", { name: "Allow full control" }));
    expect(button(dialog, "Create key")).not.toHaveAttribute("aria-disabled");
  });

  it("offers no choice that allows while the administrator forbids it", async () => {
    const { user } = show("/assistants", assistants({ forbidAllowed: true }));
    const dialog = await keyForm(user);
    expect(within(dialog).getByRole("radio", { name: "Full control" })).toBeDisabled();
    expect(within(dialog).getByRole("radio", { name: "Routine on its own" })).toBeDisabled();
    await user.click(within(dialog).getByRole("radio", { name: "Look only" }));
    const select = within(dialog).getByRole("combobox", { name: "Care" });
    expect(within(select).getByRole("option", { name: "Allowed" })).toBeDisabled();
  });
});

const change = async (user: UserEvent): Promise<HTMLElement> => {
  await user.click(await screen.findByRole("button", { name: "Change laptop" }));
  return screen.findByRole("dialog", { name: "Change laptop" });
};
const sent = (calls: Call[]): unknown[] =>
  calls.filter((c) => c.key === "PUT /api/assistants/g1/switches").map((c) => c.body);
const withGrant = (held: Grant): Record<string, Route> => ({
  ...assistants({ grants: [held] }),
  "PUT /api/assistants/g1/switches": { body: { grant: held } },
});

describe("the list of assistants", () => {
  it("waits 15 minutes with Cancel unless chosen otherwise", async () => {
    show("/assistants", withGrant({ ...grant, switches: { ...grant.switches, delete_cluster: "allowed" } }));
    const user = userEvent.setup();
    const dialog = await change(user);
    expect(within(dialog).getByRole("radio", { name: /^Wait 15 minutes/u })).toBeChecked();
  });

  it("stops and removes one, and stops all of one's own and everybody's", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({ administrator: true, grants: [grant] }),
      "PUT /api/assistants/g1/stopped": { body: { grant } },
      "DELETE /api/assistants/g1": { body: {} },
      "POST /api/assistants/stop": { body: { ended: 1 } },
    });
    const stop = async (name: string): Promise<void> => {
      await user.click(await screen.findByRole("button", { name }));
      const dialog = await screen.findByRole("dialog", { name });
      await user.click(within(dialog).getByRole("button", { name: "Stop" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    };
    await expect(screen.findByRole("row", { name: /laptop.*Ask me first.*Never/u })).resolves.toBeInTheDocument();
    await stop("Stop laptop");
    await stop("Stop my assistants");
    await stop("Stop every assistant");
    await user.click(await screen.findByRole("button", { name: "Change laptop" }));
    await user.click(await screen.findByRole("button", { name: "Remove…" }));
    const removal = await screen.findByRole("dialog", { name: "Remove laptop" });
    await user.click(within(removal).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.filter((c) => c.key === "POST /api/assistants/stop").map((c) => c.body)).toStrictEqual([
      { everyone: false },
      { everyone: true },
    ]);
    expect(calls.find((c) => c.key === "PUT /api/assistants/g1/stopped")?.body).toStrictEqual({ stopped: true });
    expect(calls.map((c) => c.key)).toContain("DELETE /api/assistants/g1");
  });

  it("starts a stopped assistant and says what a restore and an old node need", async () => {
    const off: Grant = { ...grant, stopped: true };
    const { user, calls } = show("/assistants", {
      ...assistants({
        grants: [off],
        restored: true,
        oldNodes: ["pve1 has libpve-access-control 9.0"],
      }),
      "PUT /api/assistants/g1/stopped": { body: { grant } },
    });
    await expect(screen.findByText("Restored from a backup. Check this list.")).resolves.toBeInTheDocument();
    expect(screen.getByText("pve1 has libpve-access-control 9.0")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Start laptop" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/assistants/g1/stopped")?.body).toStrictEqual({ stopped: false }),
    );
  });

  it("removes the end date, makes a new key and removes, all from Change", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({ grants: [grant] }),
      "PUT /api/assistants/g1/ends": { body: { grant } },
      "PUT /api/assistants/g1/key": { body: { grant, key: "khk_new" } },
    });
    let dialog = await change(user);
    await user.click(within(dialog).getByRole("radio", { name: "No end date" }));
    await user.click(button(dialog, "Save"));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.find((c) => c.key === "PUT /api/assistants/g1/ends")?.body).toStrictEqual({});
    expect(sent(calls)).toStrictEqual([]);
    dialog = await change(user);
    await user.click(button(dialog, "New key…"));
    const keyed = await screen.findByRole("dialog", { name: "New key for laptop" });
    await user.click(button(keyed, "New key"));
    await expect(within(keyed).findByText("khk_new")).resolves.toBeInTheDocument();
    await user.click(button(keyed, "Done"));
    dialog = await change(user);
    await user.click(button(dialog, "Remove…"));
    await expect(screen.findByRole("dialog", { name: "Remove laptop" })).resolves.toBeInTheDocument();
  });

  it("marks a key, a switched off and a signed out assistant", async () => {
    show("/assistants", assistants({ grants: [{ ...grant, made: "key", stopped: true, signedOut: true }] }));
    const row = await screen.findByRole("row", { name: /laptop/u });
    for (const mark of ["API key", "Off", "Signed out"]) {
      expect(within(row).getByText(mark)).toBeInTheDocument();
    }
  });

  it("changes what an allowed loss does, without touching the switches", async () => {
    const held: Grant = { ...grant, switches: { ...grant.switches, delete_cluster: "allowed" } };
    const { user, calls } = show("/assistants", withGrant(held));
    const dialog = await change(user);
    expect(within(dialog).getByRole("radio", { name: /^Wait 15 minutes/u })).toBeChecked();
    expect(button(dialog, "Save")).toHaveAttribute("aria-disabled", "true");
    await user.click(within(dialog).getByRole("radio", { name: "Ask me" }));
    await user.click(button(dialog, "Save"));
    await waitFor(() => expect(sent(calls)).toStrictEqual([{ switches: {}, loss: "ask" }]));
  });

  it("reads a switch the grant does not hold as off", async () => {
    const switches = Object.fromEntries(Object.entries(grant.switches).filter(([n]) => n !== "get_kubeconfig"));
    show("/assistants", withGrant({ ...grant, switches }));
    await expect(screen.findByRole("row", { name: /laptop.*Ask me first/u })).resolves.toBeInTheDocument();
  });

  it("changes a grant's switches and says to reconnect", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({ grants: [grant] }),
      "PUT /api/assistants/g1/switches": { body: { grant } },
    });
    await user.click(await screen.findByRole("button", { name: "Change laptop" }));
    const dialog = await screen.findByRole("dialog", { name: "Change laptop" });
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Secrets" }), "on");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await expect(screen.findByText("Reconnect the client to see new switches.")).resolves.toBeInTheDocument();
    expect(calls.find((c) => c.key === "PUT /api/assistants/g1/switches")?.body).toMatchObject({
      switches: { get_kubeconfig: "on" },
    });
  });

  it("forbids allowed, and shows a lost store", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({
        administrator: true,
        lost: { at: "2026-01-01T00:00:00Z", why: "The file did not open" },
      }),
      "PUT /api/assistants/policy": { text: "" },
    });
    await expect(screen.findByText("Every assistant ended")).resolves.toBeInTheDocument();
    expect(screen.getByText("The file did not open")).toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Forbid allowed for everyone" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/assistants/policy")?.body).toStrictEqual({ forbidAllowed: true }),
    );
  });

  it("says why nothing can connect", async () => {
    show(
      "/assistants",
      assistants({
        key: false,
        oauth: false,
        why: "Update libpve-access-control to 9.2.1",
      }),
    );
    await expect(screen.findByText("Update libpve-access-control to 9.2.1")).resolves.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Connect an assistant" })).toHaveAttribute("aria-disabled", "true");
  });
});

describe("the consent page", () => {
  const request: ConsentRequest = {
    client: "Claude Code",
    redirect: "127.0.0.1:33418",
    onward: "",
    forbidAllowed: false,
  };
  const consent = (asked: Partial<ConsentRequest> = {}): Record<string, Route> => ({
    ...assistants(),
    "GET /api/assistants/consent/r1": { body: { ...request, ...asked } },
    "POST /api/assistants/consent/r1": {
      body: {
        location: `${window.location.origin}/assistants/consent?request=r1#sent`,
      },
    },
  });

  it("connects with Ask me first without another click and follows the answer", async () => {
    const { user, calls } = show("/assistants/consent?request=r1", consent());
    await expect(screen.findByText("This computer")).resolves.toBeInTheDocument();
    expect(screen.getByText(/cannot check who this is.*started it just now/u)).toBeInTheDocument();
    expect(screen.queryByText("Request ends")).not.toBeInTheDocument();
    expect(screen.getByRole("radio", { name: /^Ask me first/u })).toBeChecked();
    expect(screen.getByText("With your saved Kubehenge login, it could approve itself.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(window.location.hash).toBe("#sent"));
    expect(calls.find((c) => c.key === "POST /api/assistants/consent/r1")?.body).toMatchObject({
      allow: true,
      name: "Claude Code",
      switches: { reboot_node: "approval" },
    });
  });

  it("keeps the name, switches and end date over a reload, not the tick", async () => {
    const { user } = show("/assistants/consent?request=r1", consent());
    const name = await screen.findByRole("textbox", { name: "Name" });
    await user.clear(name);
    await user.type(name, "desk");
    await user.click(screen.getByRole("radio", { name: "Full control" }));
    await user.click(screen.getByRole("checkbox", { name: "Allow full control" }));
    await user.click(screen.getByRole("radio", { name: "Ask me" }));
    await user.click(screen.getByRole("radio", { name: "On a date" }));
    const chosen = "2099-01-31";
    fireEvent.change(screen.getByLabelText("End date"), {
      target: { value: chosen },
    });
    cleanup();
    render(<App />);
    await expect(screen.findByRole("textbox", { name: "Name" })).resolves.toHaveValue("desk");
    expect(screen.getByRole("radio", { name: "Full control" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "Ask me" })).toBeChecked();
    expect(screen.getByLabelText("End date")).toHaveValue(chosen);
    expect(screen.getByRole("checkbox", { name: "Allow full control" })).not.toBeChecked();
  });

  it("signs back in to an assistant with no choices to make", async () => {
    const { user, calls } = show("/assistants/consent?request=r1", consent({ again: "desk" }));
    await user.click(await screen.findByRole("button", { name: "Connect" }));
    await waitFor(() => expect(window.location.hash).toBe("#sent"));
    expect(calls.find((c) => c.key === "POST /api/assistants/consent/r1")?.body).toStrictEqual({ allow: true });
    expect(screen.queryByRole("textbox", { name: "Name" })).not.toBeInTheDocument();
  });

  it("makes a new assistant beside the signed-out one when asked", async () => {
    const { user, calls } = show("/assistants/consent?request=r1", consent({ again: "desk" }));
    await user.click(await screen.findByRole("checkbox", { name: "New assistant" }));
    expect(screen.queryByText("Signs back in to desk, with its switches")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Connect" }));
    await waitFor(() => expect(window.location.hash).toBe("#sent"));
    expect(calls.find((c) => c.key === "POST /api/assistants/consent/r1")?.body).toMatchObject({
      allow: true,
      new: true,
    });
  });

  it("refuses without a choice", async () => {
    const { user, calls } = show("/assistants/consent?request=r1", consent());
    await user.click(await screen.findByRole("button", { name: "Refuse" }));
    await waitFor(() => expect(window.location.hash).toBe("#sent"));
    expect(calls.find((c) => c.key === "POST /api/assistants/consent/r1")?.body).toStrictEqual({ allow: false });
  });

  it.each([
    ["http://127.0.0.1:33418", "vscode.dev passes it on to 127.0.0.1", "This computer"],
    ["https://other.example", "vscode.dev passes it on to other.example", "Another computer"],
  ])("says where vscode.dev passes the answer on to for %s", async (onward, line, where) => {
    show("/assistants/consent?request=r1", consent({ redirect: "vscode.dev", onward }));
    await expect(screen.findByText(line, { exact: false })).resolves.toBeInTheDocument();
    expect(screen.getByText(where)).toBeInTheDocument();
  });
});

describe("a cluster's read-only mark", () => {
  it.each([
    [true, 2],
    [false, 1],
  ])("shows %s and sets the other", async (marked, shown) => {
    const c = { ...cluster, assistantsReadOnly: marked };
    const path = `/api/clusters/${c.namespace}/${c.name}`;
    const { user, calls } = show(`/clusters/${c.namespace}/${c.name}`, {
      ...signedIn,
      "GET /api/clusters": { body: [c] },
      [`GET ${path}`]: { body: c },
      [`PUT ${path}/assistants`]: { body: {} },
    });
    const box = await screen.findByRole("checkbox", {
      name: "Read only for assistants",
    });
    expect(box).toHaveProperty("checked", marked);
    expect(screen.getAllByText("Read only for assistants")).toHaveLength(shown);
    await user.click(box);
    await waitFor(() =>
      expect(calls.find((call) => call.key === `PUT ${path}/assistants`)?.body).toStrictEqual({ readOnly: !marked }),
    );
  });
});
