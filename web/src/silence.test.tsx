import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { api } from "./api";
import { SilenceLine, SilenceMenu } from "./silence";
import { silenceText } from "./ui";

afterEach(() => {
  vi.restoreAllMocks();
});

const menu = (over: Partial<Parameters<typeof SilenceMenu>[0]> = {}): ReturnType<typeof render> =>
  render(
    <SilenceMenu
      namespace="default"
      name="web"
      silenced={undefined}
      changing={false}
      can
      why={undefined}
      onDone={() => undefined}
      {...over}
    />,
  );

describe("silence text", () => {
  it("names the end time or the change", () => {
    const now = new Date(2026, 9, 13, 9, 0);
    expect(silenceText({ change: true }, now)).toBe("Silenced for the change");
    expect(silenceText({ until: new Date(2026, 9, 13, 10, 30).toISOString() }, now)).toMatch(/^Silenced until .*30/u);
    expect(silenceText({ until: new Date(2026, 9, 14, 10, 30).toISOString() }, now)).toMatch(/^Silenced until \S+ /u);
  });
});

describe("the silence menu", () => {
  it("silences for an hour, and offers the change only while one runs", async () => {
    const call = vi.spyOn(api, "silence").mockResolvedValue();
    const done = vi.fn();
    const { rerender } = menu({ onDone: done });
    expect(screen.queryByRole("button", { name: /until the change ends/iu, hidden: true })).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Silence web 1 hour", hidden: true }));
    expect(call).toHaveBeenCalledOnce();
    const ask = call.mock.calls[0]?.[2];
    expect(Date.parse(ask?.until ?? "") - Date.now()).toBeGreaterThan(59 * 60_000);
    expect(done).toHaveBeenCalled();
    rerender(
      <SilenceMenu namespace="default" name="web" silenced={undefined} changing can why={undefined} onDone={done} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Silence web until the change ends", hidden: true }));
    expect(call.mock.calls[1]?.[2]).toEqual({ change: true });
  });

  it("silences one machine and unsilences it", async () => {
    const call = vi.spyOn(api, "silence").mockResolvedValue();
    const off = vi.spyOn(api, "unsilence").mockResolvedValue();
    menu({ machine: "web-w-1", silenced: { until: new Date(Date.now() + 3_600_000).toISOString() } });
    await userEvent.click(screen.getByRole("button", { name: "Silence web-w-1 4 hours", hidden: true }));
    expect(call.mock.calls[0]?.[2]?.machine).toBe("web-w-1");
    await userEvent.click(screen.getByRole("button", { name: "Unsilence web-w-1", hidden: true }));
    expect(off).toHaveBeenCalledWith("default", "web", "web-w-1");
  });

  it("is off with the reason for a user who may not change the cluster", () => {
    menu({ can: false, why: "Needs the right to change" });
    expect(screen.getByRole("button", { name: "Silence web 1 hour", hidden: true }).getAttribute("aria-disabled")).toBe(
      "true",
    );
    expect(screen.getAllByText("Needs the right to change", { exact: false }).length).toBeGreaterThan(0);
  });

  it("says why a silence failed", async () => {
    vi.spyOn(api, "silence").mockRejectedValue(new Error("Too far ahead"));
    menu();
    await userEvent.click(screen.getByRole("button", { name: "Silence web 1 hour", hidden: true }));
    expect(await screen.findByText("Too far ahead.")).toBeTruthy();
  });
});

describe("the silence line", () => {
  it("shows the end and ends the silence", async () => {
    const off = vi.spyOn(api, "unsilence").mockResolvedValue();
    const done = vi.fn();
    render(
      <SilenceLine namespace="default" name="web" silenced={{ change: true }} can why={undefined} onDone={done} />,
    );
    expect(screen.getByText("Silenced for the change")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Unsilence web" }));
    expect(off).toHaveBeenCalledWith("default", "web");
    expect(done).toHaveBeenCalled();
  });
});
