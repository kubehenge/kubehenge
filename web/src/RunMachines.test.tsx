import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { assert, describe, expect, it } from "vitest";

import { RunEvents, StepHow, StepMachines } from "./RunMachines";
import type { HealthEvent, RunInfo, RunStep } from "./types";
import { dateTime } from "./ui";

const ago = (s: number): string => new Date(Date.now() - s * 1000).toISOString();

const run: RunInfo = {
  id: "change/default/db",
  kind: "change",
  namespace: "default",
  cluster: "db",
  what: "Change cluster",
  state: "running",
};

const step = (state: RunStep["state"]): RunStep => ({
  name: "Replace control planes",
  state,
  how: "One at a time.",
  machines: [
    {
      name: "db-cp-new",
      role: "control-plane",
      proxmoxNode: "pve1",
      state: "Booting",
      waiting: "Waiting for the node",
      since: ago(60),
    },
    {
      name: "db-cp-old",
      role: "control-plane",
      proxmoxNode: "pve2",
      console: "https://pve/console",
      state: "Draining",
      since: ago(30),
    },
  ],
});

interface Made {
  object: string;
  message: string;
  count?: number;
  last?: string;
}

const event = ({ object, message, count = 1, last = ago(10) }: Made): HealthEvent => ({
  source: "management",
  type: "Normal",
  reason: "Progress",
  message,
  object,
  count,
  last,
});

const every = (e: HealthEvent): boolean => e.object !== "";

const rowsOf = (): HTMLElement[] => screen.getAllByRole("row");

describe("a step's machines", () => {
  it("lists those of a running step, open, with the console where allowed", () => {
    render(<StepMachines run={run} step={step("running")} events={[]} />);
    const fresh = screen.getByRole("row", { name: /db-cp-new/u });
    const old = screen.getByRole("row", { name: /db-cp-old/u });
    expect(rowsOf()).toHaveLength(3);
    expect(screen.getByText("Machines (2)").closest("details")).toHaveProperty("open", true);
    expect(screen.getByRole("link", { name: "db-cp-new" }).getAttribute("href")).toContain("machine=db-cp-new");
    expect(within(old).getByRole("link", { name: "Console" }).getAttribute("href")).toBe("https://pve/console");
    expect(within(fresh).queryByRole("link", { name: "Console" })).toBeNull();
    expect(within(old).getByText("Draining").tagName).toBe("SPAN");
  });

  it("write the drain's times as the rest of the interface does", () => {
    const held = step("running");
    held.machines = [
      {
        name: "db-w-1",
        role: "worker",
        state: "Draining",
        waiting: "* Pod shop/web-1: cannot evict pod\nDrain times out 2026-10-13T09:16:00Z",
        since: ago(60),
      },
    ];
    render(<StepMachines run={run} step={held} events={[]} />);
    const reason = screen.getByRole("cell", { name: /cannot evict/u }).textContent;
    expect(reason).toContain("shop/web-1");
    expect(reason).toContain(`Drain times out ${dateTime("2026-10-13T09:16:00Z")}`);
  });

  it("say plainly which disruption budget keeps a drain, the controller's words behind Details", () => {
    const held = step("running");
    const raw =
      "Drain not completed yet (started at 2026-10-13T08:58:00Z):\n* Pod shop/checkout-1: cannot evict pod as it would violate the pod's disruption budget. The disruption budget checkout needs 2 healthy pods and has 2 currently\nDrain times out 2026-10-13T09:58:00Z";
    held.machines = [{ name: "db-w-1", role: "worker", state: "Draining", waiting: raw, since: ago(60) }];
    render(<StepMachines run={run} step={held} events={[]} />);
    const cell = screen.getByRole("cell", { name: /needs 2 healthy pods/u });
    expect(cell).toHaveTextContent(
      `shop/checkout-1 cannot be moved: its disruption budget needs 2 healthy pods and has only 2. Gives up at ${dateTime("2026-10-13T09:58:00Z")}`,
    );
    expect(cell).toHaveAttribute("colspan", "6");
    expect(within(cell).getByText(/cannot evict pod/u)).not.toBeVisible();
  });

  it("say a drain with no time limit in plain words, without when it gives up", () => {
    const held = step("running");
    const raw =
      "Drain not completed yet (started at 2026-10-13T08:58:00Z):\n* Pods shop/checkout-1, shop/checkout-2: cannot evict pod as it would violate the pod's disruption budget. The disruption budget db-pdb needs 2 healthy pods and has 2 currently\nNo drain time limit";
    held.machines = [{ name: "db-w-1", role: "worker", state: "Draining", waiting: raw, since: ago(60) }];
    render(<StepMachines run={run} step={held} events={[]} />);
    const cell = screen.getByRole("cell", { name: /needs 2 healthy pods/u });
    expect(cell.firstChild).toHaveTextContent(
      "shop/checkout-1, shop/checkout-2 cannot be moved: their disruption budget needs 2 healthy pods and has only 2.",
    );
    expect(cell).not.toHaveTextContent("Gives up");
  });

  it("stay closed for a finished step", () => {
    render(<StepMachines run={run} step={step("done")} events={[]} />);
    expect(screen.getByText("Machines (2)").closest("details")).toHaveProperty("open", false);
  });

  it("show only the events of the machine opened", async () => {
    const events = [
      event({ object: "Machine db-cp-new", message: "joining" }),
      event({ object: "Machine db-cp-old", message: "draining" }),
      event({ object: "Cluster db", message: "settling" }),
    ];
    render(<StepMachines run={run} step={step("running")} events={events} />);
    await userEvent.click(
      within(screen.getByRole("row", { name: /db-cp-new/u })).getByRole("button", { name: "Events" }),
    );
    const text = screen.getByRole("list", { name: "Events of db-cp-new" }).textContent;
    expect(text).toContain("joining");
    expect(text).not.toContain("draining");
    expect(text).not.toContain("settling");
  });
});

describe("the events table", () => {
  it("leaves out an event that says nothing but its machine's name", () => {
    render(<RunEvents events={[event({ object: "Machine db-md-1", message: "db-md-1" })]} of={every} />);
    expect(screen.queryByRole("table")).toBeNull();
  });
});

describe("a step's how", () => {
  it("is nothing for a step without one", () => {
    const { container } = render(<StepHow step={{ name: "Accepted", state: "done" }} />);
    expect(container.textContent).toBe("");
  });
});

describe("the events of a run", () => {
  it("read in the order the server gives them, a repeat updating its line", () => {
    const waiting = { object: "Machine x", message: "waiting for the VM", last: ago(100) };
    const cloned = event({ object: "Machine x", message: "cloned", last: ago(90) });
    const { rerender } = render(<RunEvents events={[event(waiting), cloned]} of={every} />);
    rerender(<RunEvents events={[event({ ...waiting, count: 5, last: ago(1) }), cloned]} of={every} />);
    expect(screen.getByRole("table", { name: "Events" }).textContent).toMatch(
      /waiting for the VM \(5 times\).*cloned/u,
    );
  });

  it("follow the bottom only while the reader is at it", () => {
    const sizes = { scrollHeight: 500, clientHeight: 100 };
    Object.defineProperty(HTMLElement.prototype, "scrollHeight", { configurable: true, get: () => sizes.scrollHeight });
    Object.defineProperty(HTMLElement.prototype, "clientHeight", { configurable: true, get: () => sizes.clientHeight });
    try {
      const one = event({ object: "Machine x", message: "one" });
      const two = event({ object: "Machine x", message: "two" });
      const three = event({ object: "Machine x", message: "three" });
      const { rerender } = render(<RunEvents events={[one]} of={every} />);
      const log = screen.getByRole("table", { name: "Events" }).parentElement;
      assert(log !== null);
      expect(log.scrollTop).toBe(500);
      log.scrollTop = 100;
      log.dispatchEvent(new Event("scroll"));
      sizes.scrollHeight = 600;
      rerender(<RunEvents events={[one, two]} of={every} />);
      expect(log.scrollTop).toBe(100);
      log.scrollTop = 500;
      log.dispatchEvent(new Event("scroll"));
      sizes.scrollHeight = 700;
      rerender(<RunEvents events={[one, two, three]} of={every} />);
      expect(log.scrollTop).toBe(700);
    } finally {
      Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
      Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    }
  });
});
