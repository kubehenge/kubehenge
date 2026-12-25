import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { App } from "./App";
import { assistantActions } from "./assistants-api";
import { fakeServer } from "./fake-server";

const signedIn = {
  "GET /api/session": { body: { user: "dev@pve", csrf: "c1" } },
  "GET /api/setup": { body: { appliance: false, ready: true, allowed: false } },
  "GET /api/clusters": { body: [] },
};

describe("the pages for assistants", () => {
  it.each([
    ["/assistants", "Assistants", "No assistants yet"],
    ["/approvals", "Approvals", "Nothing to approve"],
  ])("shows %s without a link to it", async (path, heading, empty) => {
    fakeServer(signedIn);
    window.history.replaceState(null, "", path);
    render(<App />);
    await expect(screen.findByRole("heading", { name: heading })).resolves.toBeInTheDocument();
    expect(screen.getByText(empty)).toBeInTheDocument();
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
