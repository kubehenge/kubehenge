import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { App } from "./App";
import { GateButton } from "./blocked";
import { fakeServer } from "./fake-server";
import { Machines } from "./Machines";
import type { Cluster, Machine } from "./types";

const base: Cluster = {
  namespace: "clusters",
  name: "web",
  class: "kubehenge-kubeadm",
  distribution: "kubeadm",
  version: "v1.36.5",
  generation: 1,
  created: new Date().toISOString(),
  deleting: false,
  phase: "Provisioned",
  available: true,
  conditions: [],
  controlPlane: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workers: { desired: 1, ready: 1, available: 1, upToDate: 1 },
  workerPools: [{ name: "md-0", class: "worker", replicas: 1 }],
  variables: {},
  pool: "/pool/kubehenge/clusters.web",
  allowed: { change: true, kubeconfig: true },
};

const machine = (name: string, role: "control-plane" | "worker", more: Partial<Machine>): Machine => ({
  name,
  role,
  ...(role === "worker" ? { pool: "md-0" } : {}),
  version: "v1.36.5",
  phase: "Running",
  ready: true,
  created: new Date().toISOString(),
  ...more,
});

describe("machine actions that cannot start", () => {
  it("say why in the menu, where a click does nothing", async () => {
    fakeServer({});
    const c = {
      ...base,
      machines: [
        machine("web-cp-1", "control-plane", { blocked: { replace: { why: "Needs 3 control-plane nodes" } } }),
      ],
    };
    const user = userEvent.setup({ delay: null });
    render(<Machines cluster={c} can why={undefined} onChanged={vi.fn<() => void>()} />);
    const replace = screen.getByRole("button", { name: "Replace web-cp-1" });
    expect(replace).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("Needs 3 control-plane nodes")).toBeInTheDocument();
    await user.click(replace);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("warn before a reboot while the cluster is changing", async () => {
    fakeServer({});
    const c = {
      ...base,
      blocked: { scale: { why: "Upgrading to v1.37.1" } },
      machines: [machine("web-w-1", "worker", { blocked: { replace: { why: "Upgrading to v1.37.1" } }, reboot: true })],
    };
    const user = userEvent.setup({ delay: null });
    render(<Machines cluster={c} can why={undefined} onChanged={vi.fn<() => void>()} />);
    await user.click(screen.getByRole("button", { name: "Reboot web-w-1" }));
    await expect(screen.findByRole("dialog", { name: "Reboot web-w-1" })).resolves.toHaveTextContent("may stall");
  });
});

describe("the header's upgrade", () => {
  it("is off before it opens when no newer VM template exists, with the way to Templates", async () => {
    window.history.replaceState(null, "", "/clusters/clusters/web");
    fakeServer({
      "GET /api/session": { body: { user: "dev@pve", csrf: "c" } },
      "GET /api/clusters/clusters/web": { body: base },
      "GET /api/versions/kubeadm": { body: { versions: ["v1.36.5"] } },
    });
    render(<App />);
    const note = await screen.findByText("No newer VM template");
    expect(note.closest(".page-actions")).not.toBeNull();
    expect(note.closest("a")).toHaveAttribute("href", "/administration/templates");
    const upgrade = screen.getByRole("button", { name: "Upgrade" });
    expect(upgrade).toHaveAttribute("aria-disabled", "true");
    expect(upgrade).toHaveAccessibleDescription("No newer VM template");
  });
});

describe("the tip on a blocked button", () => {
  it("closes on Escape and opens again on the next focus", async () => {
    render(<GateButton reason="Upgrade running">Upgrade</GateButton>);
    const button = screen.getByRole("button", { name: "Upgrade" });
    const user = userEvent.setup({ delay: null });
    act(() => button.focus());
    await user.keyboard("{Escape}");
    expect(button).toHaveAttribute("data-reason-closed");
    act(() => button.blur());
    act(() => button.focus());
    expect(button).not.toHaveAttribute("data-reason-closed");
  });

  it("closes the hovered and the focused one on the same Escape", async () => {
    render(
      <>
        <GateButton reason="Upgrade running">Upgrade</GateButton>
        <GateButton reason="Upgrade running">Scale</GateButton>
      </>,
    );
    const tips = document.querySelectorAll<HTMLElement>("[data-reason]");
    const user = userEvent.setup({ delay: null });
    // jsdom matches no :hover, so the two open tips are handed to the page's own query.
    const query = vi.spyOn(document, "querySelectorAll").mockReturnValueOnce(tips);
    await user.keyboard("{Escape}");
    query.mockRestore();
    for (const button of screen.getAllByRole("button")) {
      expect(button).toHaveAttribute("data-reason-closed");
    }
  });
});
