import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { fieldProblems, newForm, request, storageClassProblem } from "./create-form";
import { StorageClassesField } from "./StorageClasses";
import type { ClusterClass } from "./types";

const classOf = (names: string[]): ClusterClass => ({
  name: "kubehenge-rke2",
  distribution: "rke2",
  annotations: {},
  versionFormat: { pattern: String.raw`^v1\.\d+\.\d+\+rke2r\d+$` },
  variables: names.map((name) => ({ name, required: false, schema: {} })),
});

const cls = classOf(["controlPlaneEndpoint", "network", "storage", "storageClasses"]);
const fast = { name: "fast", storage: "nvme" };
const slow = { name: "slow", storage: "tank" };

describe("the create wizard's storage classes", () => {
  it("are sent only when set, for a class that defines them", () => {
    const form = { ...newForm(), name: "dev", storage: "tank" };
    expect(request(form, cls).variables).not.toHaveProperty("storageClasses");
    const withClasses = { ...form, storageClasses: [fast, slow] };
    expect(request(withClasses, cls).variables).toMatchObject({ storageClasses: [fast, slow] });
    expect(request(withClasses, classOf(["storage"])).variables).not.toHaveProperty("storageClasses");
  });

  it("are refused for a bad name, a repeat, the default's name or a missing storage", () => {
    expect(storageClassProblem([fast, slow])).toBeUndefined();
    expect(storageClassProblem([{ name: "Fast", storage: "nvme" }])).toBeDefined();
    expect(storageClassProblem([{ name: "proxmox", storage: "nvme" }])).toBe("Name proxmox is taken. Choose another");
    expect(storageClassProblem([fast, fast])).toBe("Name fast is taken. Choose another");
    expect(storageClassProblem([{ name: "fast", storage: "" }])).toBe("Choose a storage for each class");
    const form = { ...newForm(), name: "dev", storageClasses: [{ name: "proxmox", storage: "nvme" }] };
    expect(fieldProblems("Machines", form, cls).storageClasses).toBe("Name proxmox is taken. Choose another");
  });

  it("add and remove rows under Storage classes", async () => {
    const onChange = vi.fn<(rows: { name: string; storage: string }[]) => void>();
    render(<StorageClassesField rows={[fast]} storages={[]} error={undefined} onChange={onChange} />);
    expect(screen.getByText("Storage classes")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Add class" }));
    expect(onChange).toHaveBeenLastCalledWith([fast, { name: "", storage: "" }]);
    await userEvent.click(screen.getByRole("button", { name: "Remove class 1" }));
    expect(onChange).toHaveBeenLastCalledWith([]);
  });
});
