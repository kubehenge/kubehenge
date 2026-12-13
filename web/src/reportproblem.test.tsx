import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { fakeServer, reads, type Route } from "./fake-server";

const failed = {
  id: "template",
  kind: "template",
  what: "Build template",
  state: "failed",
  error: "no storage",
};

function serve(extra: Record<string, Route>): ReturnType<typeof fakeServer> {
  window.history.replaceState(null, "", "/runs/template");
  return fakeServer({
    "GET /api/session": { body: { user: "alice@pve", csrf: "c" } },
    "GET /api/runs": { body: [failed] },
    "GET /api/clusters": { body: [] },
    ...extra,
  });
}

describe("reporting a problem", () => {
  it("names a known cause and its fix in place of a report", async () => {
    const calls = serve({
      "POST /api/setup/problem": {
        body: { cause: { what: "10.0.0.5 answers, and no node of web has it", fix: "Give the nodes free addresses." } },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Report a problem" }));
    await expect(screen.findByText(/Give the nodes free addresses/u)).resolves.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open the report form" })).not.toBeInTheDocument();
    expect(calls.find((c) => c.key === "POST /api/setup/problem")?.body).toStrictEqual({
      step: "Build template",
      error: "no storage",
    });
  });

  it("offers the bundle and the prefilled form, and sends nothing itself", async () => {
    const calls = serve({
      "POST /api/setup/problem": {
        body: { url: "https://github.com/kubehenge/kubehenge/issues/new?template=bug.yml" },
      },
      "GET /api/setup/management-bundle": { text: "bundle" },
    });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockReturnValue(undefined);
    const user = userEvent.setup({ delay: null });
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Report a problem" }));
    const form = await screen.findByRole("link", { name: "Open the report form" });
    expect(form).toHaveAttribute("href", "https://github.com/kubehenge/kubehenge/issues/new?template=bug.yml");
    expect(screen.getByText(/Read it first, since a log can hold a secret/u)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Download the bundle" }));
    await waitFor(() => expect(click).toHaveBeenCalledWith());
    expect(reads(calls, "GET /api/setup/management-bundle")).toBe(1);
  });
});
