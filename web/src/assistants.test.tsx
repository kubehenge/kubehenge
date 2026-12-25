import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { assistantClients } from "./assistant-clients";
import { assistantActions, type Assistants, type ConsentRequest } from "./assistants-api";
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

const connect = async (user: UserEvent): Promise<HTMLElement> => {
  await user.click(await screen.findByRole("button", { name: "Connect an assistant…" }));
  return screen.findByRole("dialog", { name: "Connect an assistant" });
};

// keyForm opens the form that makes a key for Cursor, which takes no other way.
const keyForm = async (user: UserEvent): Promise<HTMLElement> => {
  const dialog = await connect(user);
  await user.click(within(dialog).getByRole("radio", { name: "Cursor" }));
  await user.click(within(dialog).getByRole("radio", { name: "API key" }));
  return dialog;
};

describe("the pages for assistants", () => {
  it.each([
    ["/assistants", "Assistants", "No assistants yet"],
    ["/approvals", "Approvals", "Nothing to approve"],
  ])("shows %s without a link to it", async (path, heading, empty) => {
    fakeServer({ ...assistants(), "GET /api/assistants": { body: listing } });
    window.history.replaceState(null, "", path);
    render(<App />);
    await expect(screen.findByRole("heading", { name: heading })).resolves.toBeInTheDocument();
    await expect(screen.findByText(empty)).resolves.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: heading })).not.toBeInTheDocument();
  });
});

describe("the assistants' actions route", () => {
  it("reads the actions and choices", async () => {
    const body = { categories: [], choices: [] };
    fakeServer({ "GET /api/assistants/actions": { body } });
    await expect(assistantActions()).resolves.toStrictEqual(body);
  });

  it("asks to sign in again on a lost session, as every page does", async () => {
    fakeServer({ ...signedIn, "GET /api/assistants/actions": { status: 401, body: { error: "not signed in" } } });
    window.history.replaceState(null, "", "/assistants");
    render(<App />);
    await expect(screen.findByRole("heading", { name: "Assistants" })).resolves.toBeInTheDocument();
    await expect(assistantActions()).rejects.toThrow("not signed in");
    await expect(screen.findByRole("dialog", { name: "Sign in" })).resolves.toBeInTheDocument();
  });
});

describe("connecting an assistant", () => {
  it("preselects nothing and shows switches only after a choice", async () => {
    const { user } = show("/assistants", assistants());
    const dialog = await connect(user);
    expect(within(dialog).queryAllByRole("radio", { checked: true })).toHaveLength(0);
    await user.click(within(dialog).getByRole("radio", { name: "Cursor" }));
    expect(within(dialog).getByRole("radio", { name: "API key" })).not.toBeChecked();
    expect(within(dialog).queryByRole("radio", { name: "Browser" })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole("radio", { name: "API key" }));
    expect(within(dialog).queryByRole("combobox")).not.toBeInTheDocument();
    expect(within(dialog).getByRole("radio", { name: /^Ask me first\s*Recommended$/u })).not.toBeChecked();
    expect(within(dialog).getByRole("button", { name: "Create key" })).toBeDisabled();
  });

  it("shows Custom once a switch is changed, with the warnings for logs and secrets", async () => {
    const { user } = show("/assistants", assistants());
    const dialog = await keyForm(user);
    await user.click(within(dialog).getByRole("radio", { name: "Look only" }));
    expect(within(dialog).queryByRole("radio", { name: "Custom" })).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Reboot a node" }), "allowed");
    expect(within(dialog).getByRole("radio", { name: "Custom" })).toBeChecked();
    expect(within(dialog).getByRole("combobox", { name: "All of Care" })).toHaveValue("");
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "All of Care" }), "approval");
    expect(within(dialog).getByRole("combobox", { name: "Silence alerts" })).toHaveValue("approval");
    expect(within(dialog).getByText("Logs can hold passwords and planted instructions")).toBeInTheDocument();
    expect(within(dialog).getByText("It keeps working after you stop or remove the assistant.")).toBeInTheDocument();
  });

  it("makes a key, shows it once and the client's setup", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({ privateCA: true }),
      "POST /api/assistants": { body: { grant, key: "khk_secret" } },
    });
    const dialog = await keyForm(user);
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "laptop");
    await user.click(within(dialog).getByRole("radio", { name: /^Ask me first/u }));
    await user.click(within(dialog).getByRole("button", { name: "Create key" }));
    await expect(within(dialog).findByText("khk_secret")).resolves.toBeInTheDocument();
    const steps = within(dialog).getAllByRole("listitem");
    expect(steps[0]).toHaveTextContent("Trust the CA in the system store");
    expect(dialog).toHaveTextContent("https://kubehenge.example/mcp");
    expect(dialog).toHaveTextContent(`Bearer \${env:KUBEHENGE_KEY}`);
    expect(calls.find((c) => c.key === "POST /api/assistants")?.body).toMatchObject({
      name: "laptop",
      switches: { get_logs: "on", get_kubeconfig: "off", reboot_node: "approval", delete_cluster: "approval" },
    });
  });

  it("asks for the words full control before it allows a guarded action", async () => {
    const { user } = show("/assistants", assistants());
    const dialog = await keyForm(user);
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "laptop");
    await user.click(within(dialog).getByRole("radio", { name: "Full control" }));
    expect(dialog).toHaveTextContent("Deleted data may not come back.");
    expect(within(dialog).getByRole("button", { name: "Create key" })).toBeDisabled();
    await user.type(within(dialog).getByRole("textbox", { name: "Type full control" }), "full control");
    expect(within(dialog).getByRole("button", { name: "Create key" })).toBeEnabled();
  });

  it("offers no choice that allows while the administrator forbids it", async () => {
    const { user } = show("/assistants", assistants({ forbidAllowed: true }));
    const dialog = await keyForm(user);
    expect(within(dialog).getByRole("radio", { name: "Full control" })).toBeDisabled();
    expect(within(dialog).getByRole("radio", { name: "Routine on its own" })).toBeDisabled();
    await user.click(within(dialog).getByRole("radio", { name: "Look only" }));
    const select = within(dialog).getByRole("combobox", { name: "Reboot a node" });
    expect(within(select).getByRole("option", { name: "Allowed" })).toBeDisabled();
  });

  it("repeats the call after a fresh sign-in", async () => {
    let made = 0;
    const { user } = show("/assistants", {
      ...assistants(),
      "POST /api/assistants": () => {
        made += 1;
        return made === 1
          ? { status: 403, body: { error: "sign in again", code: "sign-in-again" } }
          : { body: { grant, key: "khk_secret" } };
      },
      "GET /api/realms": { body: [{ realm: "pve", type: "pve" }] },
      "POST /api/session": { body: { user: "dev@pve", csrf: "c2" } },
    });
    const dialog = await keyForm(user);
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "laptop");
    await user.click(within(dialog).getByRole("radio", { name: "Look only" }));
    await user.click(within(dialog).getByRole("button", { name: "Create key" }));
    const proof = await screen.findByRole("dialog", { name: "Sign in again" });
    expect(proof).toHaveTextContent("An API token is a weaker check");
    await user.type(within(proof).getByRole("textbox", { name: "User name" }), "dev");
    await user.type(within(proof).getByLabelText("Password"), "secret");
    await user.click(within(proof).getByRole("button", { name: "Sign in" }));
    await expect(screen.findByText("khk_secret")).resolves.toBeInTheDocument();
    expect(made).toBe(2);
  });

  it.each(assistantClients.map((c) => [c.name, c] as const))("writes the address into %s's setup", (_, client) => {
    for (const way of client.ways) {
      expect(JSON.stringify(client.steps("https://kubehenge.example/mcp", way))).toContain(
        "https://kubehenge.example/mcp",
      );
    }
  });
});

describe("the list of assistants", () => {
  it("stops one, all of one's own, and for an administrator everybody's", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({ administrator: true, grants: [grant] }),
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
    expect(calls.filter((c) => c.key === "POST /api/assistants/stop").map((c) => c.body)).toStrictEqual([
      { everyone: false },
      { everyone: true },
    ]);
    expect(calls.map((c) => c.key)).toContain("DELETE /api/assistants/g1");
  });

  it("changes a grant's switches and says to reconnect", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({ grants: [grant] }),
      "PUT /api/assistants/g1/switches": { body: { grant } },
    });
    await user.click(await screen.findByRole("button", { name: "Change laptop" }));
    const dialog = await screen.findByRole("dialog", { name: "Change laptop" });
    await user.selectOptions(within(dialog).getByRole("combobox", { name: "Get the kubeconfig" }), "on");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await expect(screen.findByText("Reconnect the client")).resolves.toBeInTheDocument();
    expect(calls.find((c) => c.key === "PUT /api/assistants/g1/switches")?.body).toMatchObject({
      switches: { get_kubeconfig: "on" },
    });
  });

  it("forbids allowed, and shows a lost store and left-over tokens", async () => {
    const { user, calls } = show("/assistants", {
      ...assistants({
        administrator: true,
        lost: { at: "2026-01-01T00:00:00Z", why: "The file did not open" },
        leftTokens: [{ person: "dev@pve", id: "kubehenge-mcp-1" }],
      }),
      "PUT /api/assistants/policy": { text: "" },
    });
    await expect(screen.findByText("Every assistant ended")).resolves.toBeInTheDocument();
    expect(screen.getByText("The file did not open")).toBeInTheDocument();
    expect(screen.getByText("dev@pve kubehenge-mcp-1")).toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Forbid allowed for everyone" }));
    await waitFor(() =>
      expect(calls.find((c) => c.key === "PUT /api/assistants/policy")?.body).toStrictEqual({ forbidAllowed: true }),
    );
  });

  it("says why nothing can connect", async () => {
    show("/assistants", assistants({ key: false, oauth: false, why: "Update libpve-access-control to 9.2.1" }));
    await expect(screen.findByText("Update libpve-access-control to 9.2.1")).resolves.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Connect an assistant…" })).toBeDisabled();
  });
});

describe("the consent page", () => {
  const request: ConsentRequest = {
    client: "Claude Code",
    redirect: "127.0.0.1:33418",
    onward: "",
    ends: "2026-01-01T00:10:00Z",
  };
  const consent = (asked: Partial<ConsentRequest> = {}): Record<string, Route> => ({
    ...assistants(),
    "GET /api/assistants/consent/r1": { body: { ...request, ...asked } },
    "POST /api/assistants/consent/r1": {
      body: { location: `${window.location.origin}/assistants/consent?request=r1#sent` },
    },
  });

  it("allows with the chosen switches and follows the answer", async () => {
    const { user, calls } = show("/assistants/consent?request=r1", consent());
    await expect(screen.findByText("This computer")).resolves.toBeInTheDocument();
    expect(screen.getByText(/cannot check who this is/u)).toBeInTheDocument();
    const allow = screen.getByRole("button", { name: "Allow" });
    expect(allow).toBeDisabled();
    await user.click(screen.getByRole("radio", { name: /^Ask me first/u }));
    await user.click(allow);
    await waitFor(() => expect(window.location.hash).toBe("#sent"));
    expect(calls.find((c) => c.key === "POST /api/assistants/consent/r1")?.body).toMatchObject({
      allow: true,
      name: "Claude Code",
      switches: { reboot_node: "approval" },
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
  it.each([true, false])("shows %s and sets the other", async (marked) => {
    const c = { ...cluster, assistantsReadOnly: marked };
    const path = `/api/clusters/${c.namespace}/${c.name}`;
    const { user, calls } = show(`/clusters/${c.namespace}/${c.name}`, {
      ...signedIn,
      "GET /api/clusters": { body: [c] },
      [`GET ${path}`]: { body: c },
      [`PUT ${path}/assistants`]: { body: {} },
    });
    const box = await screen.findByRole("checkbox", { name: "Read only for assistants" });
    expect(box).toHaveProperty("checked", marked);
    await user.click(box);
    await waitFor(() =>
      expect(calls.find((call) => call.key === `PUT ${path}/assistants`)?.body).toStrictEqual({ readOnly: !marked }),
    );
  });
});
