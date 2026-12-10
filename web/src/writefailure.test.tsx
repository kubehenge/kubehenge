import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { api, noAnswer, noAnswerToWrite } from "./api";
import { fakeServer, held } from "./fake-server";
import { Dialog } from "./ui";

async function ask(): Promise<void> {
  try {
    await api.timeZoneCheck("Europe/Zurich");
  } catch {
    // The test reads the dialog, not the failure.
  }
}

function Asking({ onClose }: { onClose: () => void }) {
  return (
    <Dialog
      title="Check zone"
      onClose={onClose}
      onSubmit={() => {
        void ask();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary">
            Check
          </button>
        </>
      }
    >
      <p>Body</p>
    </Dialog>
  );
}

function pressEscape(): void {
  act(() => {
    fireEvent(screen.getByRole("dialog"), new Event("cancel", { cancelable: true }));
  });
}

describe("a dialog while its write runs", () => {
  it.each([
    ["answers", (h: ReturnType<typeof held>) => h.answer({ body: {} })],
    ["is lost", (h: ReturnType<typeof held>) => h.fail(new TypeError("Failed to fetch"))],
  ])("cannot be closed, and can be once the write %s", async (_, settle) => {
    const h = held();
    fakeServer({ "POST /api/setup/time-zone": h.route });
    const closed: string[] = [];
    const user = userEvent.setup({ delay: null });
    render(
      <Asking
        onClose={() => {
          closed.push("closed");
        }}
      />,
    );
    expect(screen.getByRole("button", { name: "Cancel" })).toBeEnabled();

    await user.click(screen.getByRole("button", { name: "Check" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Cancel" })).toBeDisabled());
    expect(screen.getByRole("button", { name: "Close" })).toBeDisabled();
    pressEscape();
    expect(closed).toStrictEqual([]);

    act(() => {
      settle(h);
    });
    await waitFor(() => expect(screen.getByRole("button", { name: "Cancel" })).toBeEnabled());
    expect(screen.getByRole("button", { name: "Close" })).toBeEnabled();
    pressEscape();
    expect(closed).toStrictEqual(["closed"]);
  });
});

describe("a request that gets no answer", () => {
  it("says a write may still be running, and a read does not", async () => {
    const h = held();
    fakeServer({ "POST /api/setup/time-zone": h.route });
    const write = api.timeZoneCheck("Europe/Zurich");
    h.fail(new TypeError("Failed to fetch"));
    await expect(write).rejects.toThrow(noAnswerToWrite);

    const again = held();
    fakeServer({ "GET /api/realms": again.route });
    const read = api.realms();
    again.fail(new TypeError("Failed to fetch"));
    await expect(read).rejects.toThrow(noAnswer);
  });
});
