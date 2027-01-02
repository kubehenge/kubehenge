import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { ApiTokens } from "./ApiTokens";
import { fakeServer, type Route } from "./fake-server";

const list = {
  user: "dev@pve",
  tokens: [
    { name: "ci", comment: "pipeline", privsep: true },
    { name: "all", privsep: false },
  ],
};

describe("api tokens", () => {
  it("lists tokens, creates one with its secret shown once, and revokes one", async () => {
    const routes: Record<string, Route> = {
      "GET /api/tokens": { body: list },
      "POST /api/tokens": { body: { id: "dev@pve!new", secret: "s3cret", privsep: true } },
      "DELETE /api/tokens/ci": { status: 204 },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<ApiTokens />);

    await expect(screen.findByText("pipeline")).resolves.toBeInTheDocument();
    expect(screen.getByText("Same as user")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Create token…" }));
    const create = screen.getByRole("dialog");
    expect(within(create).getByRole("radio", { name: "Same rights as me" })).toBeChecked();
    expect(within(create).getByText(/^Until /u)).toBeInTheDocument();
    await user.click(within(create).getByRole("radio", { name: "Own rights" }));
    expect(within(create).getByText(/^None until you/u)).toHaveTextContent("give it some in Proxmox VE");
    expect(within(create).getByRole("link", { name: "give it some" })).toHaveAttribute(
      "href",
      "https://kubehenge.dev/docs/clusters#who-may-do-what",
    );
    await user.click(within(create).getByRole("radio", { name: "Same rights as me" }));
    await user.click(within(create).getByRole("checkbox", { name: "Never expires" }));
    expect(within(create).getByLabelText("Expires in days")).toBeDisabled();
    await user.click(within(create).getByRole("checkbox", { name: "Never expires" }));
    await user.type(within(create).getByLabelText("Name"), "new");
    await user.click(within(create).getByRole("button", { name: "Create" }));
    const secret = await screen.findByRole("dialog", { name: "Token dev@pve!new" });
    expect(within(secret).getAllByText("s3cret").length).toBeGreaterThan(0);
    expect(calls.find((c) => c.key === "POST /api/tokens")?.body).toMatchObject({
      name: "new",
      expireDays: 365,
      privsep: false,
    });
    await user.click(within(secret).getByRole("button", { name: "Done" }));

    await user.click(screen.getByRole("button", { name: "Revoke ci" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Revoke" }));
    await expect(screen.findByRole("button", { name: "Revoke ci" })).resolves.toBeInTheDocument();
    expect(calls.map((c) => c.key)).toContain("DELETE /api/tokens/ci");
  });

  it("is read-only for a token session, with the reason", async () => {
    fakeServer({
      "GET /api/tokens": {
        body: { ...list, readOnly: "Signed in with a token. Sign in with a password to manage tokens." },
      },
    });
    render(<ApiTokens />);
    await expect(screen.findByText(/Sign in with a password/u)).resolves.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create token…" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("button", { name: "Revoke ci" })).toHaveAttribute("aria-disabled", "true");
  });
});
