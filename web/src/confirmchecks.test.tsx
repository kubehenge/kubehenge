import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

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

  it("point the etcd snapshots that wait for a key to where it is set", () => {
    render(<CreateChecks read={undefined} room={room} snapshotsWait="No snapshots until a key for store is stored" />);
    expect(screen.getByRole("link", { name: "Set the shared key" })).toHaveAttribute("href", "/administration");
  });

  it("warn once that no backups run while a key is missing", () => {
    render(<CreateChecks read={undefined} room={room} backupsWait />);
    expect(screen.getByLabelText("Before creating")).toHaveTextContent(
      "BackupsNone run until the cluster has a key Enter a key",
    );
  });
});
