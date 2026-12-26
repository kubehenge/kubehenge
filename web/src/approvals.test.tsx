import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { fakeServer, reads, type Route } from "./fake-server";
import { ApprovalsLink, FleetProvider } from "./fleet";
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

const staleProof = () => ({ status: 403, body: { error: "sign in again", code: "sign-in-again" } });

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

describe("the approvals page", () => {
  it("says when nothing is there", async () => {
    open([]);
    await expect(screen.findByText("Nothing to approve")).resolves.toBeInTheDocument();
  });

  it("shows who asks, why and what would happen, the loss first", async () => {
    open([waiting]);
    const asked = await card();
    expect(asked).toHaveTextContent("Remove nodes on default/web");
    expect(asked).toHaveTextContent("laptop, for dev@pve");
    expect(within(asked).getByRole("figure")).toHaveTextContent("The assistant's wordsThe pool is idle.");
    expect(within(asked).getByRole("list", { name: "Lost" })).toHaveTextContent("Node web-3");
    expect(within(asked).getByRole("list", { name: "Affects" })).toHaveTextContent(/^Pool workers$/u);
    expect(within(asked).getByRole("list", { name: "Kept" })).toHaveTextContent("Cluster web");
    expect(asked).toHaveTextContent("Workers3 to 2");
    expect(asked).toHaveTextContent("Less room for pods");
    expect(named(asked, "Approve")).toBeEnabled();
    expect(named(asked, "Refuse")).toBeEnabled();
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
    expect(shown).toHaveTextContent("The assistant's input");
    expect(within(shown).getByRole("group", { name: "variables.commands[0]" }).textContent).toBe(command);
    expect(within(shown).getByRole("group", { name: "volumeData" })).toHaveTextContent("false");
    expect(shown).toHaveTextContent("variables.repositoryHidden");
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
    ["expired", "Expired"],
    ["outdated", "Outdated"],
    ["unknown", "Unknown"],
  ])("says %s as %s", async (state, word) => {
    open([request({ state })], { [follow]: { body: request({ state }) } });
    await expect(card().then((c) => within(c).getByRole("status"))).resolves.toHaveTextContent(word);
  });

  it.each<RequestState>(["acting", "done", "refused", "expired", "unknown"])(
    "offers no decision once %s",
    async (state) => {
      open([request({ state })], { [follow]: { body: request({ state }) } });
      const shown = await card();
      expect(within(shown).queryByRole("button")).not.toBeInTheDocument();
    },
  );

  it("says to check the cluster when the outcome is unknown", async () => {
    open([request({ state: "unknown" })]);
    await expect(card()).resolves.toHaveTextContent("Check the cluster first");
  });

  it.each<[RequestState, string]>([
    ["done", "Approved by ops@pve"],
    ["refused", "Refused by ops@pve"],
    ["withdrawn", "Withdrawn by ops@pve"],
    ["cancelled", "Cancelled by ops@pve"],
  ])("says who decided a %s request", async (state, words) => {
    open([request({ state, by: "ops@pve", outcome: "Node gone", note: "Fine" })]);
    const shown = await card();
    expect(shown).toHaveTextContent(words);
    expect(shown).toHaveTextContent("Node gone");
    expect(shown).toHaveTextContent("Note: Fine");
  });

  it("puts what waits or runs above what has ended", async () => {
    open([
      request({ id: "a", title: "Ended", state: "done" }),
      request({ id: "b", title: "Asked" }),
      request({ id: "c", title: "Timed", state: "delayed" }),
    ]);
    await card("Ended");
    expect(screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent)).toStrictEqual([
      "Asked on default/web",
      "Timed on default/web",
      "Ended on default/web",
    ]);
  });

  it("approves with a note and shows the outcome", async () => {
    const done = request({ state: "done", by: "dev@pve", outcome: "Removed web-3" });
    const { calls, user } = open([waiting], deciding(approve, done));
    const asked = await card();
    await user.type(within(asked).getByLabelText("Note for the assistant"), "Go on");
    await user.click(named(asked, "Approve"));
    await waitFor(() => expect(asked).toHaveTextContent("Removed web-3"));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({ confirm: "", note: "Go on" });
  });

  it("refuses with a note", async () => {
    const { calls, user } = open([waiting], deciding(refuse, request({ state: "refused" })));
    const asked = await card();
    await user.type(within(asked).getByLabelText("Note for the assistant"), "Not now");
    await user.click(named(asked, "Refuse"));
    await waitFor(() => expect(within(asked).getByRole("status")).toHaveTextContent("Refused"));
    expect(calls.find((c) => c.key === refuse)?.body).toStrictEqual({ confirm: "", note: "Not now" });
    expect(within(asked).getByRole("heading", { level: 3 })).toHaveFocus();
  });

  it("approves only once the confirmation is typed", async () => {
    const asking = request({ confirm: "web" });
    const { calls, user } = open([asking], deciding(approve, request({ state: "done" }), asking));
    const asked = await card();
    const button = named(asked, "Approve");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(asked).toHaveTextContent("Type web to approve");
    await user.type(within(asked).getByLabelText("Type web"), "we{Enter}");
    expect(reads(calls, approve)).toBe(0);
    await user.type(within(asked).getByLabelText("Type web"), "b{Enter}");
    await waitFor(() => expect(reads(calls, approve)).toBe(1));
    expect(calls.find((c) => c.key === approve)?.body).toStrictEqual({ confirm: "web", note: "" });
  });

  it.each([
    ["a cluster", ["default/web"], "/clusters/default/web/options"],
    ["no cluster", [], "/administration/management"],
  ])("cannot approve what needs a secret for %s", async (_what, clusters, page) => {
    const { calls, user } = open([request({ needsSecret: true, confirm: "web", clusters })]);
    const asked = await card();
    const button = named(asked, "Approve");
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(within(asked).getByRole("link", { name: "Needs a secret. Change it on its page" })).toHaveAttribute(
      "href",
      page,
    );
    expect(within(asked).queryByLabelText("Type web")).not.toBeInTheDocument();
    await user.click(button);
    expect(reads(calls, approve)).toBe(0);
  });

  it("asks for a fresh sign-in and approves then", async () => {
    let now = waiting;
    const done = (): { body: AssistantRequest } => {
      now = request({ state: "done" });
      return { body: now };
    };
    let decide: () => { status?: number; body: unknown } = staleProof;
    const { calls, user } = open([], {
      [list]: () => ({ body: { requests: [now] } }),
      "GET /api/realms": { body: [{ realm: "pve", type: "pve", default: true }] },
      "POST /api/session": () => {
        decide = done;
        return { body: { user: "dev@pve", csrf: "c2" } };
      },
      [approve]: () => decide(),
    });
    const asked = await card();
    await user.click(named(asked, "Approve"));
    const proof = await screen.findByRole("dialog", { name: "Sign in" });
    await user.type(within(proof).getByLabelText("User name"), "dev");
    await user.type(within(proof).getByLabelText("Password"), "secret");
    await user.click(within(proof).getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(within(asked).getByRole("status")).toHaveTextContent("Done"));
    expect(reads(calls, approve)).toBe(2);
  });

  it("approves nothing when the fresh sign-in is closed", async () => {
    const { calls, user } = open([waiting], {
      "GET /api/realms": { body: [{ realm: "pve", type: "pve", default: true }] },
      [approve]: { status: 403, body: { error: "sign in again", code: "sign-in-again" } },
    });
    const asked = await card();
    await user.click(named(asked, "Approve"));
    const proof = await screen.findByRole("dialog", { name: "Sign in" });
    await user.click(within(proof).getByRole("button", { name: "Close" }));
    await expect(within(asked).findByRole("alert")).resolves.toHaveTextContent("Sign in again");
    expect(reads(calls, approve)).toBe(1);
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
    const delayed = request({ state: "delayed", runs });
    const cancelled = request({ state: "cancelled", by: "dev@pve" });
    const { calls, user } = open([delayed], deciding(refuse, cancelled, delayed));
    const asked = await card();
    expect(asked).toHaveTextContent(/Runs in (?:10|9) min/u);
    expect(named(asked, "Approve")).toBeEnabled();
    await user.click(named(asked, "Cancel"));
    await waitFor(() => expect(asked).toHaveTextContent("Cancelled by dev@pve"));
    expect(reads(calls, refuse)).toBe(1);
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

  it("keeps an ended request folded", async () => {
    open([request({ state: "done" })]);
    const shown = await card();
    expect(within(shown).getByRole("group")).not.toHaveAttribute("open");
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
