import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { fakeServer } from "./fake-server";
import { ServicesPlan } from "./ServicesPlan";

const registry = (on: boolean, why?: string): object => ({
  service: "registry",
  on,
  start: why === undefined,
  why,
  set: { sharedServices: { registry: true } },
  unset: { sharedServices: { registry: false } },
});
const metrics = {
  service: "metrics",
  on: false,
  start: true,
  memoryMiB: 2048,
  set: { sharedServices: { metrics: true }, monitoring: { enabled: true } },
};

const rows = [
  { namespace: "default", name: "web", generation: 7, live: true, ticks: [registry(false), metrics] },
  { namespace: "default", name: "far", live: false, ticks: [registry(false, "no route")] },
  {
    namespace: "default",
    name: "old",
    live: false,
    state: "WaitingForNodes",
    variables: { sharedServices: { registry: true } },
    ticks: [registry(true)],
  },
];

describe("services plan", () => {
  it("connects the ticked clusters and applies to a waiting one", async () => {
    const calls = fakeServer({
      "GET /api/services/plan": { body: rows },
      "PATCH /api/clusters/default/web": { status: 422, body: { error: "no room" } },
      "POST /api/clusters/default/old/services-apply": { status: 202 },
    });
    const user = userEvent.setup({ delay: null });
    render(<ServicesPlan />);

    await expect(screen.findByRole("checkbox", { name: "Registry for web" })).resolves.toBeChecked();
    expect(screen.getByRole("checkbox", { name: "Registry for far" })).toBeDisabled();
    expect(screen.getByRole("checkbox", { name: "Metrics for web" })).toBeChecked();
    expect(screen.getByText("+2 GiB")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Apply now" }));
    await user.click(screen.getByRole("button", { name: "Apply" }));

    expect(calls.map((c) => c.key)).toContain("POST /api/clusters/default/old/services-apply");
    expect(calls.find((c) => c.key === "PATCH /api/clusters/default/web")?.body).toStrictEqual({
      variables: { sharedServices: { registry: true, metrics: true }, monitoring: { enabled: true } },
    });
    expect(calls.map((c) => c.key)).not.toContain("PATCH /api/clusters/default/far");
    await expect(screen.findByText(/no room/u)).resolves.toBeVisible();
    expect(screen.getByRole("checkbox", { name: "Metrics for web" })).toBeChecked();
    expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled();
  });

  it("says on its row that someone else changed the cluster, and reads the plan again", async () => {
    const calls = fakeServer({
      "GET /api/services/plan": { body: rows },
      "PATCH /api/clusters/default/web": { status: 409, body: { error: "changed meanwhile" } },
    });
    const user = userEvent.setup({ delay: null });
    render(<ServicesPlan />);

    await screen.findByRole("checkbox", { name: "Registry for web" });
    await user.click(screen.getByRole("button", { name: "Apply" }));

    await expect(screen.findByText(/changed meanwhile/u)).resolves.toBeVisible();
    const sent = calls.find((c) => c.key === "PATCH /api/clusters/default/web");
    expect(sent?.headers.get("X-Kubehenge-Generation")).toBe("7");
    expect(calls.filter((c) => c.key === "GET /api/services/plan")).toHaveLength(2);
    expect(screen.getByRole("checkbox", { name: "Metrics for web" })).toBeChecked();
  });
});
