import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { Room } from "./create-form";
import { CreateChecks } from "./CreateCheck";

const room: Room = { memory: 56 * 1024 ** 3, freeMemory: 450 * 1024 ** 3, disk: 0, startDisk: 0 };

describe("the checks before creating", () => {
  it("read memory as needed against free and name the settings check in plain words", () => {
    render(<CreateChecks read={undefined} room={room} />);
    const checks = screen.getByLabelText("Before creating");
    expect(checks).toHaveTextContent("56.0 GiB needed, 450.0 GiB free");
    expect(checks).toHaveTextContent("SettingsChecking");
  });

  it("fix the etcd snapshots that wait for a key the same way as the backups", () => {
    const onKey = vi.fn<() => void>();
    render(
      <CreateChecks
        read={undefined}
        room={room}
        snapshotsWait="Snapshots do not run until a key is set"
        onKey={onKey}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Enter a key" }));
    expect(onKey).toHaveBeenCalledOnce();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("take Enter a key to the key field", () => {
    const onKey = vi.fn<() => void>();
    render(<CreateChecks read={undefined} room={room} backupsWait onKey={onKey} />);
    fireEvent.click(screen.getByRole("button", { name: "Enter a key" }));
    expect(onKey).toHaveBeenCalledOnce();
  });

  it("warn once that no backups run while a key is missing", () => {
    render(<CreateChecks read={undefined} room={room} backupsWait />);
    expect(screen.getByLabelText("Before creating")).toHaveTextContent(
      "BackupsDoes not run until the cluster has a key Enter a key",
    );
  });
});
