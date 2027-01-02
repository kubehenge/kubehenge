import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";

import { expectNoViolations } from "./axe";
import { Copy, Dialog, Field } from "./ui";

function Secret({ onClose }: { onClose: () => void }) {
  const [open, setOpen] = useState(false);
  const close = (): void => {
    setOpen(false);
    onClose();
  };
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open
      </button>
      {open && (
        <Dialog
          title="Set token"
          onClose={close}
          actions={
            <button type="button" onClick={close}>
              Cancel
            </button>
          }
        >
          <Field label="Token">{(id) => <input id={id} type="password" />}</Field>
        </Dialog>
      )}
    </>
  );
}

const pressClose = (): boolean => fireEvent(screen.getByRole("dialog"), new Event("cancel", { cancelable: true }));

function Opener({ onSubmit }: { onSubmit: (v: string) => void }) {
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState("");
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open
      </button>
      {open && (
        <Dialog
          title="Rename"
          onClose={() => setOpen(false)}
          onSubmit={() => {
            onSubmit(value);
            setOpen(false);
          }}
          actions={
            <button type="submit" className="primary" disabled={!value}>
              Save
            </button>
          }
        >
          <Field label="Name">
            {(id) => <input id={id} value={value} onChange={(e) => setValue(e.target.value)} />}
          </Field>
        </Dialog>
      )}
    </>
  );
}

describe("dialogs", () => {
  it("submit on Enter, close from the title bar, and give the focus back", async () => {
    const onSubmit = vi.fn<(v: string) => void>();
    const user = userEvent.setup({ delay: null });
    render(<Opener onSubmit={onSubmit} />);
    const open = screen.getByRole("button", { name: "Open" });

    await user.click(open);
    expect(screen.getByRole("dialog", { name: "Rename" })).toBeInTheDocument();
    expect(screen.getByLabelText("Name")).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(open).toHaveFocus();

    await user.click(open);
    await user.type(screen.getByLabelText("Name"), "web{Enter}");
    await waitFor(() => expect(onSubmit).toHaveBeenCalledWith("web"));
    expect(open).toHaveFocus();
  });

  it("ask before dropping what was typed, and give the focus back", async () => {
    const onClose = vi.fn<() => void>();
    const user = userEvent.setup({ delay: null });
    const { container } = render(<Secret onClose={onClose} />);
    const open = screen.getByRole("button", { name: "Open" });
    await user.click(open);
    const token = screen.getByLabelText("Token");
    await user.type(token, "hunter2");

    await user.keyboard("{Escape}");
    expect(screen.getByText("Discard changes?")).toBeInTheDocument();
    await expectNoViolations(container, "a dialog asking to discard");
    await user.click(screen.getByRole("button", { name: "Keep editing" }));
    expect(token).toHaveFocus();
    expect(token).toHaveValue("hunter2");

    await user.click(screen.getByRole("button", { name: "Close" }));
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(onClose).toHaveBeenCalledOnce();
    expect(open).toHaveFocus();
  });

  it("close at once when untouched or cancelled", async () => {
    const onClose = vi.fn<() => void>();
    const user = userEvent.setup({ delay: null });
    render(<Secret onClose={onClose} />);
    const open = screen.getByRole("button", { name: "Open" });

    await user.click(open);
    pressClose();
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(open).toHaveFocus();

    await user.click(open);
    await user.type(screen.getByLabelText("Token"), "hunter2");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("say when the browser refuses a copy", async () => {
    const user = userEvent.setup({ delay: null });
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("refused"));
    render(<Copy text="key" label="Copy key" />);
    await user.click(screen.getByRole("button", { name: "Copy key" }));
    await expect(screen.findByRole("alert")).resolves.toHaveTextContent("The browser refused to copy.");
  });
});
