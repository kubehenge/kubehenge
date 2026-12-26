import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { demoReason, markDemoOff } from "./demo";

describe("the demo", () => {
  it("turns submits and downloads off with the reason, once", () => {
    document.body.innerHTML =
      '<form><button type="submit">Save</button></form><a download href="/x">File</a><button type="button" data-write>Log</button><button type="button">Close</button><button type="submit">Add to plan</button>';
    markDemoOff(document.body);
    markDemoOff(document.body);
    const save = document.querySelector<HTMLElement>('button[type="submit"]');
    expect(save).toHaveAttribute("data-reason", demoReason);
    expect(document.querySelectorAll("[data-demo-note]")).toHaveLength(1);
    expect(document.querySelector("a")).toHaveAttribute("aria-disabled", "true");
    expect(document.querySelector("[data-write]")).toHaveAttribute("data-reason", demoReason);
    expect(document.querySelectorAll("[data-demo-off]")).toHaveLength(3);
    expect(screen.getByRole("button", { name: "Add to plan" })).not.toHaveAttribute("data-demo-off");
  });

  it("leaves what assistants change on", () => {
    document.body.innerHTML = '<section data-demo-on><form><button type="submit">Approve</button></form></section>';
    markDemoOff(document.body);
    expect(screen.getByRole("button", { name: "Approve" })).not.toHaveAttribute("data-demo-off");
  });
});
