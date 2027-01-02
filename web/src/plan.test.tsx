import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { fakeServer, type Answer, type Call, type Route } from "./fake-server";
import { restoreKept } from "./kept-state";
import { PlanScope } from "./ManagementPlan";
import { minimalSettings, offered } from "./settings-fixture";
import type { ManagementSettings, SetupStatus } from "./types";

const saved: ManagementSettings = { ...minimalSettings, searchDomains: ["lan.example"] };

const ready = (over: Partial<SetupStatus> = {}): SetupStatus => ({
  appliance: true,
  ready: true,
  allowed: true,
  settings: saved,
  settingsStamp: "a",
  ...over,
});

const accepted: Route = { status: 202, body: {} };

const serve = (status: () => SetupStatus, post: Route = accepted, errors: string[] = []) =>
  fakeServer({
    ...offered,
    "GET /api/session": { body: { user: "root@pam", csrf: "c1" } },
    "GET /api/setup": (): Answer => ({ body: status() }),
    "POST /api/setup/check": { body: { errors, warnings: [] } },
    "POST /api/setup": post,
    "GET /api/templates": { body: { templates: [] } },
    "GET /api/runs": { body: [] },
    "GET /api/clusters": { body: [] },
    "GET /api/fleet/health": { body: [] },
  });

const open = (page: string): UserEvent => {
  window.history.replaceState(null, "", `/administration/${page}`);
  const user = userEvent.setup({ delay: null });
  render(<App />);
  return user;
};

const goTo = async (user: UserEvent, page: RegExp): Promise<void> =>
  user.click(screen.getByRole("link", { name: page }));

const typeIn = async (user: UserEvent, label: string, value: string): Promise<void> => {
  const field = await screen.findByLabelText(label);
  await user.clear(field);
  await user.type(field, value);
};

const changeSearch = async (user: UserEvent, value: string): Promise<void> => {
  await user.click(await screen.findByRole("button", { name: "Change DNS and time" }));
  await typeIn(user, "Search domains", value);
};

const applyPlan = async (user: UserEvent): Promise<void> => {
  await user.click(screen.getByRole("button", { name: "Review plan" }));
  await user.click(within(screen.getByRole("dialog", { name: "Review plan" })).getByRole("button", { name: "Apply" }));
};

const posts = (calls: Call[]): Call[] => calls.filter((c) => c.key === "POST /api/setup");

const keptText = (): string =>
  Array.from({ length: sessionStorage.length }, (_, i) => sessionStorage.getItem(sessionStorage.key(i) ?? "")).join("");

describe("one management draft", () => {
  it("sends the changes of three pages as one request", async () => {
    const calls = serve(() => ready());
    const user = open("network");
    await changeSearch(user, "corp.example");
    await goTo(user, /^Proxmox VE/u);
    await user.click(await screen.findByRole("button", { name: "Change Cluster options" }));
    await user.click(screen.getByRole("checkbox", { name: "Explain failed joins" }));
    await goTo(user, /^Activity/u);
    await user.click(await screen.findByRole("button", { name: "Change Recorded" }));
    await user.click(screen.getByRole("checkbox", { name: /List with their user/u }));
    expect(screen.getByText("3 changes")).toBeVisible();
    await applyPlan(user);
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]?.body).toMatchObject({
      settings: { searchDomains: ["corp.example"], nodeBootLogs: false, apiAuditLog: false },
    });
  });

  it("shows the stop of a check once, and the Apply button still says it", async () => {
    serve(() => ready(), accepted, ["That search domain is not one."]);
    const user = open("network");
    await changeSearch(user, "corp.example");
    await user.click(screen.getByRole("button", { name: "Review plan" }));
    const review = within(screen.getByRole("dialog", { name: "Review plan" }));
    await expect(review.findByText("That search domain is not one.")).resolves.toBeVisible();
    expect(review.getAllByText("That search domain is not one.")).toHaveLength(1);
    expect(review.getByRole("button", { name: "Apply" })).toHaveAccessibleDescription("That search domain is not one.");
  });

  it("keeps the draft over a reload and never stores the proxy password", async () => {
    serve(() => ready());
    const user = open("network");
    await user.click(await screen.findByRole("button", { name: "Add Proxy" }));
    await typeIn(user, "Proxy address", "http://proxy.example:3128");
    await typeIn(user, "Proxy user", "alice");
    await typeIn(user, "Proxy password", "hunter2");
    await goTo(user, /^Proxmox VE/u);
    expect(screen.getByText("1 change")).toBeVisible();
    expect(keptText()).toContain("proxy.example");
    expect(keptText()).not.toContain("hunter2");
    restoreKept();
    await goTo(user, /^Network/u);
    await expect(screen.findByDisplayValue("http://proxy.example:3128")).resolves.toBeVisible();
    expect(screen.getByLabelText("Proxy password")).toHaveValue("");
    expect(screen.getByText("Type it again: Proxy password")).toBeVisible();
  });

  it("goes on taking changes while a run goes, without applying them", async () => {
    serve(() =>
      ready({ job: { user: "root@pam", kind: "apply" as const, started: "2026-01-01T10:00:00Z", state: "running" } }),
    );
    const user = open("network");
    await changeSearch(user, "corp.example");
    const review = screen.getByRole("button", { name: "Review plan" });
    expect(review).toHaveAttribute("aria-disabled", "true");
    expect(review).toHaveAttribute("data-reason", "Available when the run ends");
  });

  const failed = {
    user: "root@pam",
    kind: "apply" as const,
    started: "2026-01-01T10:00:00Z",
    state: "failed" as const,
  };

  it("keeps the plan when a run stops before the settings are written", async () => {
    let status = ready();
    serve(
      () => status,
      () => {
        status = ready({ job: failed });
        return { status: 202, body: failed };
      },
    );
    const user = open("network");
    await changeSearch(user, "corp.example");
    await applyPlan(user);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByText("1 change")).toBeVisible();
    expect(screen.getByDisplayValue("corp.example")).toBeVisible();
  });

  it("empties the plan and offers to apply again when a run fails later", async () => {
    let status = ready();
    serve(
      () => status,
      (body) => {
        // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- what the app sent
        const { settings } = body as { settings: ManagementSettings };
        status = ready({ settings, settingsStamp: "b", settingsUnapplied: true, job: failed });
        return { status: 202, body: failed };
      },
    );
    const user = open("network");
    await changeSearch(user, "corp.example");
    await applyPlan(user);
    await expect(screen.findByText("Saved, not applied")).resolves.toBeVisible();
    expect(screen.getByRole("button", { name: "Apply again" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
  });

  it("shows what another person set for a field of a page that is not open", async () => {
    let status = ready();
    const calls = serve(() => status);
    const user = open("network");
    await changeSearch(user, "corp.example");
    await goTo(user, /^Proxmox VE/u);
    status = ready({ settings: { ...saved, searchDomains: ["other.example"] }, settingsStamp: "b" });
    await applyPlan(user);
    const dialog = within(screen.getByRole("dialog", { name: "Review plan" }));
    await expect(dialog.findByText(/other\.example meanwhile/u)).resolves.toBeVisible();
    expect(posts(calls)).toHaveLength(0);
    await user.click(dialog.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(posts(calls)).toHaveLength(1));
    expect(posts(calls)[0]?.body).toMatchObject({ settings: { searchDomains: ["corp.example"] } });
  });

  it("takes one row out of the plan", async () => {
    serve(() => ready());
    const user = open("network");
    await changeSearch(user, "corp.example");
    await typeIn(user, "Time servers", "time.example.net");
    await user.click(screen.getByRole("button", { name: "Review plan" }));
    await user.click(screen.getByRole("button", { name: "Remove Search domains" }));
    expect(screen.queryByRole("rowheader", { name: "Search domains" })).not.toBeInTheDocument();
    expect(screen.getByRole("rowheader", { name: "Time servers" })).toBeVisible();
    expect(screen.getByLabelText("Search domains")).toHaveValue("lan.example");
  });

  it("starts the draft only once the set-up status is there", () => {
    const view = render(
      <PlanScope status={undefined} reload={() => Promise.resolve()}>
        <p>loading</p>
      </PlanScope>,
    );
    expect(view.getByText("loading")).toBeVisible();
    view.rerender(
      <PlanScope status={ready()} reload={() => Promise.resolve()}>
        <p>loaded</p>
      </PlanScope>,
    );
    expect(view.getByText("loaded")).toBeVisible();
    expect(screen.queryByRole("region", { name: "Plan" })).not.toBeInTheDocument();
  });
});
