import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { AppliancePage } from "./AppliancePage";
import { fakeServer, type Route } from "./fake-server";
import { ManagementBackups } from "./ManagementBackups";
import { ExportBox, FleetBackupWarning, SnapshotKey } from "./ManagementRecovery";
import type { ManagementBackups as Backups } from "./types";
import { StatePassphrase } from "./ui";

const passphrase = "correct horse battery staple";

const off: Backups = { targets: ["minio", "aws"], keysStored: false };

const on: Backups = {
  snapshotKey: true,
  settings: {
    target: "minio",
    everyHours: 6,
    keep: 28,
    by: "root@pam",
    since: "2027-03-01T12:00:00Z",
  },
  last: {
    name: "20270301T120000Z-v1.36.5.db.age",
    time: "2027-03-01T12:00:00Z",
    kubernetesVersion: "v1.36.5",
  },
  next: "2027-03-01T18:00:00Z",
  targets: ["minio", "aws"],
  keysStored: true,
};

const snapshots = {
  snapshots: [
    {
      name: "20270301T120000Z-v1.36.5.db.age",
      time: "2027-03-01T12:00:00Z",
      kubernetesVersion: "v1.36.5",
      size: 2048,
    },
    {
      name: "20270301T060000Z-v1.36.4.db.age",
      time: "2027-03-01T06:00:00Z",
      kubernetesVersion: "v1.36.4",
    },
  ],
};

const replaceKey = async (unreadableSpecs: string[]): Promise<void> => {
  fakeServer({ "POST /api/appliance/spec-key/rotation": { body: { ...on, unreadableSpecs } } });
  const user = userEvent.setup({ delay: null });
  render(<ExportBox backups={{ ...on, specKey: true }} onChanged={vi.fn<() => void>()} />);
  await user.click(screen.getByRole("button", { name: "Replace key" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Replace key" })).not.toHaveAttribute("aria-disabled"));
};

describe("management cluster backups", () => {
  it("says which specs are not in the target", async () => {
    fakeServer({
      "GET /api/appliance/etcd-backups": {
        body: {
          ...on,
          specsUnstored: {
            clusters: ["default/db", "default/web"],
            reason: "Access Denied.",
            since: "2027-03-01T12:00:00Z",
          },
        },
      },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
    });
    render(<ManagementBackups />);
    const line = await screen.findByText("The specs of 2 clusters are not in the backup target: Access Denied.");
    expect(line).toHaveAttribute("role", "alert");
  });

  it("asks to confirm a restore while clusters are busy", async () => {
    const calls = fakeServer({
      "GET /api/appliance/etcd-backups": { body: on },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
      "POST /api/appliance/etcd-backups/snapshots/20270301T060000Z-v1.36.4.db.age/restore": {
        status: 202,
        body: { user: "root@pam", kind: "etcd-restore", started: "2027-03-01T19:00:00Z", state: "running", log: [] },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<ManagementBackups busy={["db", "web"]} />);

    await user.click(await screen.findByRole("button", { name: "Restore from 20270301T060000Z-v1.36.4.db.age" }));
    const dialog = within(screen.getByRole("dialog", { name: "Restore etcd snapshot" }));
    expect(dialog.getByText("Busy clusters: db, web. They lose their changes.")).toBeInTheDocument();
    expect(dialog.getByRole("button", { name: "Restore" })).toHaveAttribute("aria-disabled", "true");
    await user.type(dialog.getByLabelText("State passphrase"), passphrase);
    expect(dialog.getByRole("button", { name: "Restore" })).toHaveAttribute("aria-disabled", "true");
    await user.click(dialog.getByLabelText("Restore anyway"));
    await user.click(dialog.getByRole("button", { name: "Restore" }));
    await screen.findByRole("link", { name: "Follow the run" });
    expect(calls.at(-1)?.body).toStrictEqual({ passphrase, confirm: true });
  });

  it("takes the target's key with nothing typed", async () => {
    const calls = fakeServer({
      "GET /api/appliance/etcd-backups": { body: { ...off, targetKeys: ["minio"] } },
      "PUT /api/appliance/etcd-backups": { body: on },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
    });
    const user = userEvent.setup({ delay: null });
    render(<ManagementBackups />);

    await user.click(await screen.findByRole("button", { name: "Set up" }));
    const dialog = within(screen.getByRole("dialog", { name: "Set up etcd backups" }));
    await user.selectOptions(dialog.getByLabelText("Target"), "minio");
    expect(dialog.getByText("Target's key")).toBeInTheDocument();
    expect(dialog.queryByLabelText("Access key ID")).not.toBeInTheDocument();
    await user.type(dialog.getByLabelText("State passphrase"), passphrase);
    await user.click(dialog.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.find((c) => c.key === "PUT /api/appliance/etcd-backups")?.body).toMatchObject({
      accessKeyID: "",
      secretAccessKey: "",
    });
  });

  it("sets backups up with a target, the keys and the passphrase", async () => {
    const routes: Record<string, Route> = {
      "GET /api/appliance/etcd-backups": { body: off },
      "PUT /api/appliance/etcd-backups": { body: on },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
    };
    const calls = fakeServer(routes);
    const user = userEvent.setup({ delay: null });
    render(<ManagementBackups />);

    await user.click(await screen.findByRole("button", { name: "Set up" }));
    const dialog = screen.getByRole("dialog", {
      name: "Set up etcd backups",
    });
    const save = within(dialog).getByRole("button", { name: "Save" });
    await user.selectOptions(within(dialog).getByLabelText("Target"), "minio");
    await user.type(within(dialog).getByLabelText("Access key ID"), "AKID");
    await user.type(within(dialog).getByLabelText("Secret access key"), "secret");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.type(within(dialog).getByLabelText("State passphrase"), passphrase);
    routes["GET /api/appliance/etcd-backups"] = { body: on };
    await user.click(save);

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.find((c) => c.key === "PUT /api/appliance/etcd-backups")?.body).toStrictEqual({
      target: "minio",
      everyHours: 6,
      keep: 28,
      accessKeyID: "AKID",
      secretAccessKey: "secret",
      passphrase,
      specRecipients: [],
      useTargetKey: false,
    });
    await expect(screen.findByText(/^Every 6 h, newest 28 kept/u)).resolves.toBeInTheDocument();
    await expect(screen.findAllByRole("button", { name: /^Restore from /u })).resolves.toHaveLength(2);
  });

  it("keeps the stored keys when they are left empty", async () => {
    const calls = fakeServer({
      "GET /api/appliance/etcd-backups": { body: on },
      "PUT /api/appliance/etcd-backups": { body: on },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
    });
    const user = userEvent.setup({ delay: null });
    render(<ManagementBackups />);

    await user.click(await screen.findByRole("button", { name: "Change" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).queryByLabelText("Access key ID")).not.toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Replace" })).toBeInTheDocument();
    await user.clear(within(dialog).getByLabelText("Backups to keep"));
    await user.type(within(dialog).getByLabelText("Backups to keep"), "10");
    await user.type(within(dialog).getByLabelText("State passphrase"), `${passphrase}{Enter}`);
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("PUT /api/appliance/etcd-backups"));
    expect(calls.find((c) => c.key === "PUT /api/appliance/etcd-backups")?.body).toMatchObject({
      keep: 10,
      accessKeyID: "",
      secretAccessKey: "",
    });
  });

  it("sends the extra recipients one per line and shows the stored ones", async () => {
    const stored = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p";
    const calls = fakeServer({
      "GET /api/appliance/etcd-backups": {
        body: { ...on, settings: { target: "minio", everyHours: 6, keep: 28, specRecipients: [stored] } },
      },
      "PUT /api/appliance/etcd-backups": { body: on },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
    });
    const user = userEvent.setup({ delay: null });
    render(<ManagementBackups />);

    await user.click(await screen.findByRole("button", { name: "Change" }));
    const recipients = within(screen.getByRole("dialog")).getByLabelText("Extra age keys");
    expect(recipients).toHaveValue(stored);
    await user.type(recipients, "{Enter}  {Enter}age1second");
    await user.type(within(screen.getByRole("dialog")).getByLabelText("State passphrase"), `${passphrase}{Enter}`);
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("PUT /api/appliance/etcd-backups"));
    expect(calls.find((c) => c.key === "PUT /api/appliance/etcd-backups")?.body).toMatchObject({
      specRecipients: [stored, "age1second"],
    });
  });

  it("warns in the fleet header once the key exists and no export was taken", async () => {
    fakeServer({ "GET /api/appliance/etcd-backups": { body: { ...on, exportDue: true, specKey: true } } });
    render(<FleetBackupWarning />);
    await expect(screen.findByText(/Stored Secrets open only with this appliance/u)).resolves.toBeInTheDocument();
  });

  it("replaces the recovery key and shows an unfinished re-seal", async () => {
    const calls = fakeServer({
      "POST /api/appliance/spec-key/rotation": {
        status: 500,
        body: { error: "not every stored spec is re-sealed, run it again" },
      },
    });
    const user = userEvent.setup({ delay: null });
    render(<ExportBox backups={{ ...on, specKey: true, specKeyPending: true }} onChanged={vi.fn<() => void>()} />);
    expect(screen.getByText("Re-seal unfinished. Replace the key again.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Replace key" }));
    await expect(screen.findByText(/run it again/u)).resolves.toBeInTheDocument();
    expect(calls.map((c) => c.key)).toContain("POST /api/appliance/spec-key/rotation");
  });

  it("shows nothing after replacing the key when every spec was re-sealed", async () => {
    await replaceKey([]);
    expect(screen.queryByText(/cannot be opened/u)).not.toBeInTheDocument();
  });

  it("says how many specs a key replacement could not re-seal", async () => {
    await replaceKey(["a", "b"]);
    expect(screen.getByText("Did not re-seal 2 stored specs. They cannot be opened.")).toBeInTheDocument();
  });

  it("offers a generated export passphrase in view, and the snapshot key as a download", async () => {
    const calls = fakeServer({
      "POST /api/appliance/export": { text: "bundle" },
      "POST /api/appliance/etcd-backups/key": { text: "AGE-SECRET-KEY-PQ-1EXAMPLE\n" },
    });
    const saved = vi.fn<(b: Blob) => string>(() => "blob:file");
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: saved, revokeObjectURL: vi.fn<() => void>() }));
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockReturnValue();
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <ExportBox backups={on} onChanged={vi.fn<() => void>()} />
        <SnapshotKey />
      </StatePassphrase>,
    );

    await user.click(screen.getByRole("button", { name: "Download snapshot key" }));
    await waitFor(() => expect(saved).toHaveBeenCalledOnce());

    await user.click(screen.getByRole("button", { name: "Export…" }));
    const dialog = within(screen.getByRole("dialog", { name: "Export state" }));
    const field = dialog.getByRole("textbox", { name: "Export passphrase" });
    expect(field).toHaveProperty("value", expect.stringMatching(/^(?:[a-z2-9]{4}-){4}[a-z2-9]{4}$/u));
    expect(dialog.getByRole("button", { name: "Copy" })).toBeEnabled();
    await user.click(dialog.getByRole("button", { name: "Export" }));
    await waitFor(() => expect(saved).toHaveBeenCalledTimes(2));
    expect(calls.map((c) => c.key)).toContain("POST /api/appliance/export");
    const made = JSON.stringify(calls.find((c) => c.key === "POST /api/appliance/export"));
    const shown = await dialog.findByText(/^(?:[a-z2-9]{4}-){4}[a-z2-9]{4}$/u);
    expect(made).toContain(shown.textContent);
    expect(dialog.getByRole("button", { name: "Copy" })).toBeEnabled();
    await user.click(dialog.getByText("Close", { selector: "button" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("warns for an install with only the backup volume, and offers its export", async () => {
    fakeServer({
      "GET /api/appliance/etcd-backups": {
        body: { targets: [], keysStored: false, exportDue: true, volume: { claim: "backups" }, snapshotKey: true },
      },
    });
    const { unmount } = render(<FleetBackupWarning />);
    await expect(screen.findByText(/Export due/u)).resolves.toBeInTheDocument();
    unmount();
    render(<AppliancePage status={{ appliance: true, ready: true, allowed: true }} />);
    await expect(screen.findByRole("heading", { name: "Appliance export" })).resolves.toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Download snapshot key" })).not.toHaveLength(0);
  });

  it("keeps the fleet header quiet while the export is due but no key exists", async () => {
    const calls = fakeServer({ "GET /api/appliance/etcd-backups": { body: { ...on, exportDue: true } } });
    const { container } = render(<FleetBackupWarning />);
    await waitFor(() => expect(calls.map((c) => c.key)).toContain("GET /api/appliance/etcd-backups"));
    expect(container).toBeEmptyDOMElement();
  });

  it("says why a snapshot failed, and points to a target when there is none", async () => {
    const routes: Record<string, Route> = {
      "GET /api/appliance/etcd-backups": {
        body: {
          ...on,
          error: "talos: no node answered",
          failed: "2027-03-01T18:00:00Z",
        },
      },
      "GET /api/appliance/etcd-backups/snapshots": {
        body: { snapshots: [], error: "bucket not found" },
      },
    };
    fakeServer(routes);
    const { unmount } = render(<ManagementBackups />);
    await expect(screen.findByText("Failed")).resolves.toBeInTheDocument();
    expect(screen.getByText("Talos: no node answered.")).toBeInTheDocument();
    await expect(screen.findByText("Bucket not found.")).resolves.toBeInTheDocument();
    unmount();

    routes["GET /api/appliance/etcd-backups"] = {
      body: { targets: [], keysStored: false },
    };
    render(<ManagementBackups />);
    await expect(screen.findByText("Add a backup target below.")).resolves.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Set up" })).not.toBeInTheDocument();
  });

  it("restores a snapshot with the passphrase, and not during a run", async () => {
    const calls = fakeServer({
      "GET /api/appliance/etcd-backups": { body: on },
      "GET /api/appliance/etcd-backups/snapshots": { body: snapshots },
      "POST /api/appliance/etcd-backups/snapshots/20270301T060000Z-v1.36.4.db.age/restore": {
        status: 202,
        body: {
          user: "root@pam",
          kind: "etcd-restore",
          started: "2027-03-01T19:00:00Z",
          state: "running",
          log: [],
        },
      },
    });
    const user = userEvent.setup({ delay: null });
    const { rerender } = render(<ManagementBackups />);

    await user.click(
      await screen.findByRole("button", {
        name: "Restore from 20270301T060000Z-v1.36.4.db.age",
      }),
    );
    const dialog = screen.getByRole("dialog", {
      name: "Restore etcd snapshot",
    });
    expect(within(dialog).getByText(/Wipes etcd on every control-plane node/u)).toBeInTheDocument();
    const restore = within(dialog).getByRole("button", { name: "Restore" });
    expect(restore).toHaveAttribute("aria-disabled", "true");
    await user.type(within(dialog).getByLabelText("State passphrase"), passphrase);
    await user.click(restore);
    await expect(screen.findByRole("link", { name: "Follow the run" })).resolves.toHaveAttribute(
      "href",
      "/runs/management-cluster",
    );
    expect(calls.at(-1)?.body).toStrictEqual({ passphrase, confirm: false });

    await user.click(screen.getByRole("button", { name: "Done" }));
    rerender(
      <ManagementBackups
        blocked={{ managementRestore: { why: "Applying management cluster", link: "/runs/management-cluster" } }}
      />,
    );
    for (const b of screen.getAllByRole("button", { name: /^Restore from /u })) {
      expect(b).toHaveAttribute("aria-disabled", "true");
    }
  });
});
