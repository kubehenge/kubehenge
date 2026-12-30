import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { fakeServer, reads, type Route } from "./fake-server";
import { ApprovalsLink, FleetProvider } from "./fleet";
import { secretWords } from "./request-words";
import { followRequest, type AssistantRequest, type RequestState } from "./requests-api";

const signedIn = {
  "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
  "GET /api/setup": { body: { appliance: false, ready: true, allowed: false } },
  "GET /api/clusters": { body: [] },
};

const list = "GET /api/assistants/requests";
const approve = "POST /api/assistants/requests/r1/approve";
const refuse = "POST /api/assistants/requests/r1/refuse";
const follow = "GET /api/assistants/requests/r1?wait=true";

const waiting: AssistantRequest = {
  id: "r1",
  assistant: "laptop",
  person: "dev@pve",
  title: "Remove nodes",
  reason: "The pool is idle.",
  clusters: ["default/web"],
  state: "waiting",
  digest: "d1",
  created: new Date().toISOString(),
  preview: {
    touched: [
      { kind: "Node", name: "web-3" },
      { kind: "Pool", name: "workers" },
    ],
    lost: [{ kind: "Node", name: "web-3" }],
    kept: [{ kind: "Cluster", name: "web" }],
    changes: [{ name: "Workers", old: "3", new: "2" }],
    warnings: [{ code: "capacity", text: "Less room for pods" }],
  },
};

const request = (over: Partial<AssistantRequest>): AssistantRequest => ({ ...waiting, ...over });

function open(requests: AssistantRequest[], routes: Record<string, Route> = {}, path = "/approvals") {
  const calls = fakeServer({ ...signedIn, [list]: { body: { requests } }, ...routes });
  window.history.replaceState(null, "", path);
  render(<App />);
  return { calls, user: userEvent.setup({ delay: null }) };
}

// Answers as a server whose list shows what a decision made of the request.
function deciding(key: string, after: AssistantRequest, before = waiting): Record<string, Route> {
  let now = before;
  return {
    [list]: () => ({ body: { requests: [now] } }),
    [key]: () => {
      now = after;
      return { body: after };
    },
  };
}

const card = (title = "Remove nodes"): Promise<HTMLElement> =>
  screen.findByRole("article", { name: new RegExp(`^${title}`, "u") });

const named = (shown: HTMLElement, name: string): HTMLElement => within(shown).getByRole("button", { name });

async function secretField(name: string, action: string, label: string) {
  const asking = request({ action, secrets: [name] });
  const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
  const field = within(await screen.findByRole("article")).getByLabelText(label);
  return { calls, field, send: () => user.type(field, "{Enter}") };
}

describe("the approvals page", () => {
  it("says when nothing is there", async () => {
    open([]);
    await expect(screen.findByText("Nothing to approve")).resolves.toBeInTheDocument();
  });

  it("shows who asks, why and what would happen, the loss first", async () => {
    open([waiting]);
    const asked = await card();
    expect(asked).toHaveTextContent("Remove nodes on web");
    expect(asked).toHaveTextContent("laptop asks for dev@pve");
    expect(within(asked).getByRole("figure")).toHaveTextContent(
      /^laptop asks for dev@pve, \d+s agoThe pool is idle\.$/u,
    );
    expect(within(asked).getByRole("list", { name: "You lose" })).toHaveTextContent("Node web-3");
    expect(within(asked).getByRole("list", { name: "Affects" })).toHaveTextContent(/^Pool workers$/u);
    expect(within(asked).getByRole("list", { name: "Kept" })).toHaveTextContent("Cluster web");
    expect(asked).toHaveTextContent("Workers3 to 2");
    expect(asked).toHaveTextContent("Less room for pods");
    expect(named(asked, "Approve")).toBeEnabled();
    expect(named(asked, "Refuse")).toBeEnabled();
  });

  it.each<{ what: string; title: string; over: Partial<AssistantRequest>; words: string[] }>([
    {
      what: "removing a credential",
      title: "Remove a credential",
      over: {
        action: "change_credential",
        preview: {
          touched: [{ kind: "Credential", name: "gitops of default/web" }],
          changes: [{ name: "gitops", old: "stored", new: "removed" }],
        },
      },
      words: [
        "Remove a credential",
        "Git loginstored to removed",
        "Credential Git login of web",
        "What uses it stops working.",
      ],
    },
    {
      what: "replacing the appliance's certificate",
      title: "Replace the appliance's certificate",
      over: {
        action: "change_certificate",
        clusters: [],
        preview: { touched: [], changes: [{ name: "certificate", old: "installer", new: "appliance-ca" }] },
      },
      words: ["Replace the appliance's certificate", "installer to appliance CA", "Replaces the certificate in use."],
    },
    {
      what: "importing the appliance's state",
      title: "Import state into this appliance",
      over: {
        action: "change_management_cluster",
        clusters: [],
        secrets: ["exportPassphrase"],
        preview: { touched: [], changes: [{ name: "state", new: "imported" }] },
      },
      words: ["Import state into this appliance", "Export passphrase", "Loads the exported state into this appliance."],
    },
    {
      what: "removing the management cluster",
      title: "Remove the management cluster",
      over: {
        action: "remove_management_cluster",
        clusters: [],
        preview: { touched: [], lost: [{ kind: "Appliance part", name: "management cluster VMs" }] },
      },
      words: ["Remove the management cluster", "Deletes the management cluster, templates, pools, users and roles."],
    },
    {
      what: "replacing the upgrade token",
      title: "Replace the upgrade token",
      over: {
        action: "set_appliance_upgrades",
        clusters: [],
        preview: { touched: [], changes: [{ name: "token", old: "", new: "new" }] },
      },
      words: ["Replace token"],
    },
  ])("says what $what does", async ({ title, over, words }) => {
    open([request(over)]);
    const shown = await card(title);
    for (const word of words) {
      expect(shown).toHaveTextContent(word);
    }
  });

  it.each([
    ["newPassphrase", "New state passphrase"],
    ["privateKey", "Private key"],
    ["keyPassphrase", "Key passphrase"],
    ["externalAccountBinding.hmacKey", "ACME HMAC key"],
    ["notify-email.server", "Mail server"],
    ["dnsCredentials.CF_DNS_API_TOKEN", "CF_DNS_API_TOKEN"],
    ["log-audit.password", "audit password"],
  ])("labels the secret %s", (name, label) => {
    expect(secretWords(name).label).toBe(label);
  });

  it("says when the assistant gave no reason", async () => {
    const { reason: _, ...silent } = waiting;
    open([silent]);
    const shown = await card();
    expect(shown).toHaveTextContent("No reason given");
  });

  it("shows every value the assistant wrote, whole, and names a hidden one", async () => {
    const command = "systemctl stop kubelet\nrm -rf /var/lib/kubelet";
    open([
      request({
        input: [
          { field: "variables.commands[0]", value: command },
          { field: "variables.repository", value: "", hidden: true },
          { field: "volumeData", value: "false" },
        ],
      }),
    ]);
    const shown = await card();
    expect(shown).toHaveTextContent("Also sent by laptop");
    expect(within(shown).getByRole("group", { name: "Variables commands[0]" }).textContent).toBe(command);
    expect(within(shown).getByRole("group", { name: "Volume data" })).toHaveTextContent("false");
    expect(shown).toHaveTextContent("Variables repositoryHidden");
  });

  it.each<[RequestState, string]>([
    ["waiting", "Waiting"],
    ["delayed", "Delayed"],
    ["acting", "Running"],
    ["done", "Done"],
    ["failed", "Failed"],
    ["refused", "Refused"],
    ["withdrawn", "Withdrawn"],
    ["cancelled", "Cancelled"],
    ["outdated", "Outdated"],
    ["unknown", "Unknown"],
  ])("says %s as %s", async (state, word) => {
    open([request({ state })], { [follow]: { body: request({ state }) } }, "/approvals/r1");
    await expect(card().then((c) => within(c).getByRole("status"))).resolves.toHaveTextContent(word);
  });

  it.each<RequestState>(["acting", "done", "refused", "unknown"])("offers no decision once %s", async (state) => {
    open([request({ state })], { [follow]: { body: request({ state }) } }, "/approvals/r1");
    const shown = await card();
    expect(within(shown).queryByRole("button")).not.toBeInTheDocument();
  });

  it("says to check the cluster when the outcome is unknown", async () => {
    open([request({ state: "unknown" })], {}, "/approvals/r1");
    await expect(card()).resolves.toHaveTextContent("Check the cluster first");
  });

  it.each<[RequestState, string]>([
    ["done", "Approved by ops@pve"],
    ["refused", "Refused by ops@pve"],
    ["withdrawn", "Withdrawn by ops@pve"],
    ["cancelled", "Cancelled by ops@pve"],
  ])("says who decided a %s request", async (state, words) => {
    open([request({ state, by: "ops@pve", outcome: "Node gone", note: "Fine" })], {}, "/approvals/r1");
    const shown = await card();
    expect(shown).toHaveTextContent(words);
    expect(shown).toHaveTextContent("Node gone");
    expect(shown).toHaveTextContent("Note: Fine");
  });

  it("lists several requests as links, what waits or runs above what has ended", async () => {
    open([
      request({ id: "a", title: "Ended", state: "done" }),
      request({ id: "b", title: "Asked" }),
      request({ id: "c", title: "Timed", state: "delayed", preview: {} }),
    ]);
    await screen.findByRole("heading", { name: "Waiting" });
    expect(screen.getByRole("heading", { name: "Decided" })).toBeInTheDocument();
    const rows = ["Waiting", "Decided"].flatMap((name) =>
      within(screen.getByRole("list", { name })).getAllByRole("link"),
    );
    expect(rows.map((r) => r.getAttribute("href"))).toStrictEqual(["/approvals/b", "/approvals/c", "/approvals/a"]);
    expect(rows[0]).toHaveTextContent("Asked on webDestructivelaptop asks for dev@pve");
    expect(rows[1]).not.toHaveTextContent("Destructive");
    expect(rows[2]).toHaveTextContent("laptop for dev@pve");
    expect(screen.queryByRole("article")).not.toBeInTheDocument();
  });

  it("heads no group when every row is of one kind", async () => {
    open([request({ id: "a", title: "Ended", state: "done" }), request({ id: "b", title: "Old", state: "refused" })]);
    await screen.findByRole("list", { name: "Requests" });
    expect(screen.queryByRole("heading", { name: "Decided" })).not.toBeInTheDocument();
  });

  it("opens a row's card at its own address", async () => {
    const { user } = open([waiting, request({ id: "b", title: "Other" })]);
    await user.click(await screen.findByRole("link", { name: /^Other on web/u }));
    await expect(card("Other on web")).resolves.toBeInTheDocument();
    expect(window.location.pathname).toBe("/approvals/b");
  });

  it("names an unknown action by its own title and loses by the preview", async () => {
    open([request({ action: "brand_new", title: "Shrink the pool" })]);
    const asked = await card("Shrink the pool on web");
    expect(named(asked, "Approve")).toHaveClass("danger");
  });

  it.each([
    [
      { action: "change_settings", preview: { effect: "workers" as const, replaced: 2 } },
      "Replaces 2 workers one by one.",
    ],
    [{ action: "change_settings", preview: { effect: "none" as const } }, "Replaces no machine."],
    [{ action: "add_nodes", preview: { effect: "scales" as const, added: 1 } }, "Adds 1 machine."],
    [{ action: "upgrade_appliance", preview: {} }, "Clusters keep running."],
    [
      { action: "change_management_cluster", preview: { read: [{ kind: "Appliance part", name: "settings" }] } },
      "Applies the settings and brings the management cluster to them.",
    ],
  ])("says what %o does to what runs", async (over, line) => {
    open([request(over)]);
    await expect(screen.findByRole("article")).resolves.toHaveTextContent(line);
  });

  it("offers no backup where backups are off, and drops the asked one", async () => {
    const asking = request({
      action: "delete_cluster",
      answers: { backup: "take_first" },
      preview: { warnings: [{ code: "no-backup", text: "No backup" }] },
    });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await card("Delete cluster web");
    expect(asked).toHaveTextContent("Backups are off");
    expect(within(asked).queryByRole("checkbox")).not.toBeInTheDocument();
    await user.click(named(asked, "Delete cluster"));
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
    expect(calls.find((c) => c.key === approve)?.body).toMatchObject({ answers: { backup: "none" } });
  });

  it("approves with a note and shows the outcome", async () => {
    const done = request({ state: "done", by: "dev@pve", outcome: "Removed web-3" });
    const { calls, user } = open([waiting], deciding(approve, done));
    const asked = await card();
    await user.type(within(asked).getByLabelText("Note for the assistant"), "Go on");
    await user.click(named(asked, "Approve"));
    await waitFor(() => expect(asked).toHaveTextContent("Removed web-3"));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({ confirm: "", note: "Go on", digest: "d1" });
  });

  it("refuses with a note", async () => {
    const { calls, user } = open([waiting], deciding(refuse, request({ state: "refused" })));
    const asked = await card();
    await user.type(within(asked).getByLabelText("Note for the assistant"), "Not now");
    await user.click(named(asked, "Refuse"));
    await waitFor(() => expect(within(asked).getByRole("status")).toHaveTextContent("Refused"));
    expect(calls.find((c) => c.key === refuse)?.body).toStrictEqual({ confirm: "", note: "Not now" });
    await waitFor(() => expect(within(asked).getByRole("heading", { level: 3 })).toHaveFocus());
  });

  it("approves only once the confirmation is typed", async () => {
    const asking = request({ confirm: "web" });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await card();
    const button = named(asked, "Approve");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(asked).toHaveTextContent("Type web first");
    await user.type(within(asked).getByLabelText("Type web"), "we{Enter}");
    expect(reads(calls, approve)).toBe(0);
    await user.type(within(asked).getByLabelText("Type web"), "b{Enter}");
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({ confirm: "web", note: "", digest: "d1" });
  });

  it("stays disabled and says what is missing until the name and each secret are filled in", async () => {
    const asking = request({ confirm: "web", secrets: ["gitops.username", "gitops.password"] });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await card();
    const button = named(asked, "Approve");
    expect(asked).toHaveTextContent("Type web first");
    await user.type(within(asked).getByLabelText("Type web"), "web{Enter}");
    expect(asked).toHaveTextContent("Enter the Git user name first");
    await user.type(within(asked).getByLabelText("Git user name"), "git{Enter}");
    expect(asked).toHaveTextContent("Enter the Git password first");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(reads(calls, approve)).toBe(0);
    const password = within(asked).getByLabelText("Git password");
    expect(password).toHaveAttribute("type", "password");
    await user.type(password, "hunter2");
    await user.click(button);
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({
      confirm: "web",
      note: "",
      secrets: { "gitops.username": "git", "gitops.password": "hunter2" },
      digest: "d1",
    });
  });

  it.each([
    ["proxy.password", "apply_settings", "Proxy password"],
    ["backup.accessKeyID", "create_cluster", "Access key ID"],
    ["backup.secretAccessKey", "create_cluster", "Secret access key"],
  ])("lets %s of %s stay empty and says optional", async (name, action, label) => {
    const { calls, field, send } = await secretField(name, action, label);
    expect(field).toHaveAccessibleDescription("Optional");
    await send();
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
  });

  it.each([
    ["passphrase", "apply_settings", "State passphrase"],
    ["backup.accessKeyID", "change_backups", "Access key ID"],
  ])("waits for %s of %s", async (name, action, label) => {
    const { calls, field, send } = await secretField(name, action, label);
    expect(field).not.toHaveAccessibleDescription("Optional");
    await send();
    expect(reads(calls, approve)).toBe(0);
  });

  it("wants both backup keys once one is typed", async () => {
    const asking = request({ action: "create_cluster", secrets: ["backup.accessKeyID", "backup.secretAccessKey"] });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await screen.findByRole("article");
    await user.type(within(asked).getByLabelText("Access key ID"), "id{Enter}");
    expect(asked).toHaveTextContent("Enter the Secret access key first");
    expect(reads(calls, approve)).toBe(0);
  });

  it("shows Approve disabled with who can approve, and nothing to fill in", async () => {
    const asking = request({
      cannotApprove: "only ops@pve approves this",
      action: "delete_cluster",
      answers: { backup: "take_first" },
      confirm: "web",
      secrets: ["gitops.password"],
    });
    const { calls, user } = open([asking]);
    const asked = await card("Delete cluster web");
    const button = named(asked, "Delete cluster");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(asked).toHaveTextContent("Only ops@pve approves this.");
    expect(within(asked).queryByLabelText("Type web")).not.toBeInTheDocument();
    expect(within(asked).queryByLabelText("Git password")).not.toBeInTheDocument();
    expect(within(asked).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(named(asked, "Refuse")).toBeEnabled();
    await user.click(button);
    expect(reads(calls, approve)).toBe(0);
  });

  it.each([
    ["take_first", true],
    ["have_one", false],
  ])("sends no backup choice left at %s", async (answer, ticked) => {
    const asking = request({ action: "delete_cluster", answers: { backup: answer } });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await card("Delete cluster web");
    expect(within(asked).getByRole("checkbox", { name: "Back up first" })).toHaveProperty("checked", ticked);
    await user.click(named(asked, "Delete cluster"));
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({ confirm: "", note: "", digest: "d1" });
  });

  it.each([
    ["take_first", "none"],
    ["have_one", "take_first"],
  ])("sends the backup choice changed from %s to %s", async (answer, backup) => {
    const asking = request({ action: "delete_cluster", answers: { backup: answer } });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await card("Delete cluster web");
    await user.click(within(asked).getByRole("checkbox", { name: "Back up first" }));
    await user.click(named(asked, "Delete cluster"));
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({
      confirm: "",
      note: "",
      answers: { backup },
      digest: "d1",
    });
  });

  it("says a deletion in a person's words and leaves out what it shows twice", async () => {
    open([
      request({
        action: "delete_cluster",
        clusters: ["clusters/legacy"],
        confirm: "legacy",
        input: [{ field: "settings.tokenId", value: "capmox-2" }],
        preview: {
          lost: [
            { kind: "Machine", name: "legacy-a" },
            { kind: "Machine", name: "legacy-b" },
          ],
          changes: [{ name: "proxmox.token", old: "capmox", new: "capmox-2" }],
          warnings: [{ code: "no-backup", text: "No backup" }],
        },
        answers: { backup: "none" },
      }),
    ]);
    const shown = await card("Delete cluster legacy");
    expect(shown).toHaveTextContent("2 machineslegacy-a, legacy-b");
    expect(shown).toHaveTextContent("Proxmox VE API tokencapmox to capmox-2");
    expect(shown).not.toHaveTextContent("Also sent by");
    expect(within(shown).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(named(shown, "Delete cluster")).toHaveAttribute("aria-disabled", "true");
  });

  it("shows the answers as the assistant's words", async () => {
    open(
      [request({ state: "done", answers: { backup: "have_one", findings: "accept", other: "raw" } })],
      {},
      "/approvals/r1",
    );
    const shown = await card();
    expect(within(shown).getByRole("figure", { hidden: true })).toHaveTextContent(
      /BackupHave oneUpgrade findingsAcceptotherraw$/u,
    );
    expect(within(shown).queryByRole("checkbox")).not.toBeInTheDocument();
  });

  it("shows a new token once, to the person who approved", async () => {
    const done = request({ state: "done" });
    const { user } = open([waiting], {
      ...deciding(approve, done),
      [approve]: { body: { ...done, once: "dev@pve!ci=s3cret" } },
    });
    const asked = await card();
    await user.click(named(asked, "Approve"));
    await expect(within(asked).findByText("dev@pve!ci=s3cret")).resolves.toBeInTheDocument();
    expect(named(asked, "Copy token")).toBeEnabled();
  });

  it.each([
    [[], "Makes an API token with no rights yet, for a year. Only you see it, once."],
    [
      [{ code: "all-rights", text: "Has all your rights" }],
      "Makes an API token with all your rights, for a year. Only you see it, once.",
    ],
  ])("says what a new API token is, with warnings %j", async (warnings, said) => {
    const changes = [{ name: "API token", old: "", new: "ci" }];
    open([request({ action: "change_access", title: "Change access", preview: { changes, warnings } })]);
    await expect(screen.findByText(said)).resolves.toBeInTheDocument();
  });

  it("keeps an approved change in sight until it runs, to cancel or to run without its backup", async () => {
    const held = request({
      action: "delete_cluster",
      confirm: "web",
      answers: { backup: "take_first" },
      by: "root@pam",
      held: "waiting for the backup",
    });
    const { calls, user } = open([held], deciding(approve, { ...held, state: "acting" }, held), "/approvals/r1");
    const asked = await card("Delete");
    expect(within(asked).getByText("Waiting for the backup")).toBeInTheDocument();
    expect(within(asked).getByText("Approved by root@pam")).toBeInTheDocument();
    expect(within(asked).queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
    expect(named(asked, "Cancel")).toBeEnabled();
    await user.click(named(asked, "Delete now without a backup"));
    expect(reads(calls, approve)).toBe(1);
  });

  it("reads a new cluster's values plainly, each on its own row", async () => {
    const creation = request({
      action: "create_cluster",
      clusters: ["default/data2"],
      input: [
        { field: "variables.network.dnsServers[0]", value: "10.0.0.1" },
        { field: "variables.network.gateway", value: "10.0.0.1" },
        { field: "workerReplicas", value: "2" },
      ],
      preview: {
        changes: [
          { name: "cluster", old: "none", new: "data2" },
          { name: "dnsServers", new: "10.0.0.1" },
          { name: "gateway", new: "10.0.0.1" },
          { name: "workers", new: "2" },
        ],
      },
    });
    open([creation], {}, "/approvals/r1");
    const asked = await card("Create");
    expect(within(asked).getByText("DNS servers")).toBeInTheDocument();
    expect(asked).not.toHaveTextContent("Set to");
    expect(asked).not.toHaveTextContent("none to");
    expect(asked).not.toHaveTextContent("Also sent");
  });

  it("shows a refusal of the approval and reads the list again", async () => {
    const { calls, user } = open([waiting], {
      [approve]: { status: 409, body: { error: "the cluster is busy. Approve again once it has finished" } },
    });
    const asked = await card();
    const before = reads(calls, list);
    await user.click(named(asked, "Approve"));
    await expect(within(asked).findByRole("alert")).resolves.toHaveTextContent("busy");
    await waitFor(() => expect(reads(calls, list)).toBeGreaterThan(before));
  });

  it("counts a delayed request down, and cancels it", async () => {
    const runs = new Date(Date.now() + 600_000).toISOString();
    const delayed = request({ action: "remove_nodes", state: "delayed", runsAt: runs });
    const cancelled = request({ state: "cancelled", by: "dev@pve" });
    const { calls, user } = open([delayed], deciding(refuse, cancelled, delayed));
    const asked = await card();
    expect(asked).toHaveTextContent(/Runs in (?:10:00|9:\d\d)/u);
    expect(named(asked, "Remove nodes now")).toBeEnabled();
    await user.click(named(asked, "Cancel"));
    await waitFor(() => expect(asked).toHaveTextContent("Cancelled by dev@pve"));
    expect(reads(calls, refuse)).toBe(1);
  });

  it.each([
    [{ action: "delete_cluster" }, "Deletes its machines and persistent volumes"],
    [{ action: "replace_machine", preview: { controlPlane: false } }, "then adds a new worker"],
  ])("says what happens, as the dialog for %o does", async (over, line) => {
    open([request(over)], {}, "/approvals/r1");
    await expect(screen.findByRole("article")).resolves.toHaveTextContent(line);
  });

  it("marks an upgrade with a finding and offers it anyway", async () => {
    const warnings = [{ code: "unaccepted-findings", text: "An API goes away", stops: true }];
    open([request({ action: "upgrade_cluster", preview: { warnings } })]);
    const asked = await card();
    expect(asked).toHaveTextContent("Apps may stop working during the upgrade");
    expect(named(asked, "Upgrade anyway")).toHaveClass("danger");
    expect(screen.getByText("Upgrade finding")).toBeInTheDocument();
  });

  it("follows a running request until it ends", async () => {
    const { calls } = open([request({ state: "acting" })], {
      [follow]: { body: request({ state: "done", outcome: "Removed web-3" }) },
    });
    const shown = await card();
    await waitFor(() => expect(within(shown).getByRole("status")).toHaveTextContent("Removed web-3"));
    expect(reads(calls, follow)).toBe(1);
  });

  it("opens the request its address names", async () => {
    open([request({ state: "done" })], {}, "/approvals?request=r1");
    const shown = await card();
    await waitFor(() => expect(within(shown).getByRole("heading", { level: 3 })).toHaveFocus());
    expect(within(shown).getByRole("group")).toHaveAttribute("open");
  });

  it("shows only the request its own address names", async () => {
    open([request({ state: "done" }), request({ id: "b", title: "Other" })], {}, "/approvals/r1");
    const shown = await card();
    await waitFor(() => expect(within(shown).getByRole("heading", { level: 3 })).toHaveFocus());
    expect(screen.getAllByRole("article")).toHaveLength(1);
    expect(screen.getByRole("link", { name: "All requests" })).toHaveAttribute("href", "/approvals");
  });

  it("says when its own address names none", async () => {
    open([waiting], {}, "/approvals/gone");
    await expect(screen.findByText("No such request")).resolves.toBeInTheDocument();
  });

  it("lists an ended request as a row", async () => {
    open([request({ state: "done" })]);
    await expect(screen.findByRole("link", { name: /^Remove nodes on web/u })).resolves.toHaveTextContent("Done");
    expect(screen.queryByRole("article")).not.toBeInTheDocument();
  });
});

describe("a read that waits for a request", () => {
  it("lasts longer than the server holds it", async () => {
    vi.useFakeTimers();
    fakeServer({
      [follow]: () =>
        // oxlint-disable-next-line promise/avoid-new -- the server answers late
        new Promise((resolve) => {
          setTimeout(() => {
            resolve({ body: waiting });
          }, 45_000);
        }),
    });
    const answer = followRequest("r1");
    await vi.advanceTimersByTimeAsync(45_000);
    await expect(answer).resolves.toMatchObject({ id: "r1" });
  });
});

describe("the link to the approvals", () => {
  it("counts what waits", async () => {
    fakeServer({
      ...signedIn,
      [list]: {
        body: {
          requests: [waiting, request({ id: "b", state: "delayed" }), request({ id: "c", state: "done" })],
        },
      },
    });
    render(
      <FleetProvider>
        <ApprovalsLink path="/" />
      </FleetProvider>,
    );
    await expect(screen.findByRole("link", { name: "Approvals 2 waiting" })).resolves.toHaveAttribute(
      "href",
      "/approvals",
    );
  });

  it("shows no count when nothing waits", async () => {
    const calls = fakeServer(signedIn);
    render(
      <FleetProvider>
        <ApprovalsLink path="/approvals" />
      </FleetProvider>,
    );
    await waitFor(() => expect(reads(calls, list)).toBe(1));
    expect(screen.getByRole("link", { name: "Approvals" })).toHaveAttribute("aria-current", "page");
  });
});
