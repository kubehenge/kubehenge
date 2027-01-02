import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { fakeServer } from "./fake-server";
import { ServicesPlan } from "./ServicesPlan";

const rows = [
  { namespace: "default", name: "web", registry: false, live: true },
  { namespace: "default", name: "far", registry: false, live: false, why: "no route" },
  {
    namespace: "default",
    name: "old",
    registry: true,
    live: false,
    state: "WaitingForNodes",
    shared: { registry: true },
  },
];

describe("services plan", () => {
  it("connects the ticked clusters and applies to a waiting one", async () => {
    const calls = fakeServer({
      "GET /api/services/plan": { body: rows },
      "PATCH /api/clusters/default/web": { body: {} },
      "POST /api/clusters/default/old/services-apply": { status: 202 },
    });
    const user = userEvent.setup({ delay: null });
    render(<ServicesPlan />);

    await expect(screen.findByRole("checkbox", { name: "Registry for web" })).resolves.toBeChecked();
    expect(screen.getByRole("checkbox", { name: "Registry for far" })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: "Apply now" }));
    await user.click(screen.getByRole("button", { name: "Apply" }));

    expect(calls.map((c) => c.key)).toContain("POST /api/clusters/default/old/services-apply");
    expect(calls.find((c) => c.key === "PATCH /api/clusters/default/web")?.body).toStrictEqual({
      variables: { sharedServices: { registry: true } },
    });
    expect(calls.map((c) => c.key)).not.toContain("PATCH /api/clusters/default/far");
  });
});
