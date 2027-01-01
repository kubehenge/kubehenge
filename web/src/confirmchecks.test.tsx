import { fireEvent, render, screen } from "@testing-library/react";
import type { JSX } from "react";
import { describe, expect, it, vi } from "vitest";

import { changedRows, type Room } from "./create-form";
import { ConfirmStep, CreateChecks, useCreateCheck } from "./CreateCheck";
import { fakeServer } from "./fake-server";
import type { CreateRequest } from "./types";

const room: Room = { memory: 56 * 1024 ** 3, freeMemory: 450 * 1024 ** 3, disk: 0, startDisk: 0 };

const request: CreateRequest = {
  name: "web",
  class: "kubehenge-k3s",
  version: "v1.35.9+k3s1",
  controlPlaneReplicas: 1,
  workerReplicas: 1,
  variables: {},
};

function Confirm(): JSX.Element {
  const { read } = useCreateCheck(request, true);
  return <ConfirmStep read={read} room={room} summary={[]} onStep={vi.fn<() => void>()} />;
}

describe("the open part of Confirm", () => {
  it("keeps the node OS, the load balancer and etcd snapshots out of Defaults", () => {
    const rows: [string, string][] = [
      ["Node OS", "AlmaLinux 10"],
      ["Load balancer", "Cilium"],
      ["etcd snapshots", "Off"],
    ];
    expect(changedRows(rows, rows).changed).toStrictEqual(rows);
  });
});

describe("the checks before creating", () => {
  it("read memory as needed against free and name the settings check in plain words", () => {
    render(<CreateChecks read={undefined} room={room} />);
    const checks = screen.getByLabelText("Before creating");
    expect(checks).toHaveTextContent("56.0 GiB needed, 450.0 GiB free");
    expect(checks).toHaveTextContent("SettingsChecking");
  });

  it("fix the etcd snapshots that wait for a key the same way as the backups", () => {
    const onKey = vi.fn<() => void>();
    render(<CreateChecks read={undefined} room={room} snapshotsWait="Needs a storage access key" onKey={onKey} />);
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

  it("fix a key that both backups and snapshots wait for in one row", () => {
    render(<CreateChecks read={undefined} room={room} backupsWait snapshotsWait="Needs a storage access key" />);
    expect(screen.getByLabelText("Before creating")).toHaveTextContent("Backups, etcd snapshots");
    expect(screen.getAllByRole("button", { name: "Enter a key" })).toHaveLength(1);
  });

  it("call settings the API server took valid, and name each Edit for its step", () => {
    const onStep = vi.fn<() => void>();
    render(
      <ConfirmStep
        read={{ check: { manifest: "" } }}
        room={room}
        summary={[{ step: "Network", changed: [["Load balancer", "kube-vip"]], rest: [] }]}
        onStep={onStep}
      />,
    );
    expect(screen.getByLabelText("Before creating")).toHaveTextContent("SettingsValid");
    fireEvent.click(screen.getByRole("button", { name: "Edit Network" }));
    expect(onStep).toHaveBeenCalledWith("Network");
  });

  it("show the node OS and the load balancer even where they are the defaults'", () => {
    const rows: [string, string][] = [
      ["Node OS", "Ubuntu"],
      ["Load balancer", "kube-vip"],
      ["MTU", "1500"],
    ];
    expect(changedRows(rows, rows).changed).toStrictEqual(rows.slice(0, 2));
  });

  it("show what the API server warns of", async () => {
    const warning = "SSH does not go through the proxy.";
    fakeServer({ "POST /api/clusters?dryRun=All": { body: { manifest: "kind: Cluster", warnings: [warning] } } });
    render(<Confirm />);
    await expect(screen.findByText(warning)).resolves.toHaveClass("warning");
  });

  it("warn once that no backups run while a key is missing", () => {
    render(<CreateChecks read={undefined} room={room} backupsWait />);
    expect(screen.getByLabelText("Before creating")).toHaveTextContent("BackupsNeeds a storage access key Enter a key");
  });
});
