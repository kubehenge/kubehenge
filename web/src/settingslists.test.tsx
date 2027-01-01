import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { api } from "./api";
import { fakeServer } from "./fake-server";
import { minimalSettings } from "./settings-fixture";
import { BackupTargetsSection, IdentityProvidersSection } from "./SettingsLists";
import type { ManagementSettings, SetupStatus } from "./types";
import { StatePassphrase } from "./ui";

const offsite = { name: "offsite", bucket: "backups" };
const provider = { issuerURL: "https://id.example.net", clientID: "kubehenge" };

const statusOf = (settings: ManagementSettings, why?: string): SetupStatus => ({
  appliance: true,
  ready: true,
  allowed: true,
  settings,
  ...(why === undefined ? {} : { blocked: { apply: { why } } }),
});

const none = (): void => undefined;

const job = { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running" };

const newest = (settings: ManagementSettings) =>
  fakeServer({
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings, settingsStamp: "b" } },
    "POST /api/setup": { status: 202, body: job },
  });

async function deleteAndApply(shown: ManagementSettings): Promise<ReturnType<typeof userEvent.setup>> {
  const user = userEvent.setup({ delay: null });
  render(
    <StatePassphrase value={false}>
      <BackupTargetsSection status={statusOf(shown)} onStarted={none} />
    </StatePassphrase>,
  );
  await user.click(screen.getByRole("button", { name: "Delete offsite" }));
  await user.click(screen.getByRole("button", { name: "Apply" }));
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Apply" }));
  return user;
}

describe("a list applied after someone else saved", () => {
  const onsite = { name: "onsite", bucket: "local" };
  const shown = { ...minimalSettings, backupTargets: [offsite] };

  it("changes only its own part of the newest settings, and says which version it read", async () => {
    const calls = newest({ ...shown, mtu: 1450 });
    await deleteAndApply(shown);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    const sent = calls.findLast((c) => c.key === "POST /api/setup");
    expect(sent?.body).toStrictEqual({ settings: { ...minimalSettings, mtu: 1450 }, passphrase: "" });
    expect(sent?.headers.get("X-Kubehenge-Settings")).toBe("b");
  });

  it("takes over a target someone else added, without asking", async () => {
    const calls = newest({ ...shown, backupTargets: [offsite, onsite] });
    await deleteAndApply(shown);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.findLast((c) => c.key === "POST /api/setup")?.body).toStrictEqual({
      settings: { ...minimalSettings, backupTargets: [onsite] },
      passphrase: "",
    });
  });

  it("names who removed an edited target, and takes that on request", async () => {
    const entry = { at: new Date().toISOString(), user: "anna@pve", what: "management cluster apply started" };
    const calls = fakeServer({
      "GET /api/setup": {
        body: { appliance: true, ready: true, allowed: true, settings: minimalSettings, settingsStamp: "b" },
      },
      "GET /api/activity?days=1": { body: { since: entry.at, entries: [entry], events: [] } },
    });
    const user = userEvent.setup({ delay: null });
    render(
      <StatePassphrase value={false}>
        <BackupTargetsSection status={statusOf(shown)} onStarted={none} />
      </StatePassphrase>,
    );
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.type(screen.getByLabelText("Bucket"), "-new");
    await user.click(screen.getByRole("button", { name: "Update target" }));
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Apply" }));
    await expect(screen.findByText(/^anna@pve removed offsite \d+s ago$/u)).resolves.toBeVisible();
    expect(calls.map((c) => c.key)).not.toContain("POST /api/setup");
    await user.click(screen.getByRole("button", { name: "Use theirs" }));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText("offsite: backups-new at AWS S3")).not.toBeInTheDocument();
  });
});

describe("backup targets section", () => {
  it("offers no Apply until the list has changed", async () => {
    const user = userEvent.setup({ delay: null });
    render(
      <BackupTargetsSection status={statusOf({ ...minimalSettings, backupTargets: [offsite] })} onStarted={none} />,
    );
    expect(screen.queryByRole("button", { name: "Apply" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete offsite" }));
    expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled();
  });

  it("keeps an edited target listed and saves it only as the list shows it", async () => {
    const user = userEvent.setup({ delay: null });
    render(
      <BackupTargetsSection status={statusOf({ ...minimalSettings, backupTargets: [offsite] })} onStarted={none} />,
    );
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.type(screen.getByLabelText("Bucket"), "-new");
    expect(screen.getByText("offsite: backups at AWS S3")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Apply" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("button", { name: "Apply" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.type(screen.getByLabelText("Bucket"), "-new");
    await user.click(screen.getByRole("button", { name: "Update target" }));
    expect(screen.getByText("offsite: backups-new at AWS S3")).toBeVisible();
    expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled();
  });

  it("keeps a target in use and names what uses it", async () => {
    const user = userEvent.setup({ delay: null });
    const status = statusOf({ ...minimalSettings, backupTargets: [offsite] });
    render(<BackupTargetsSection status={{ ...status, targetUsers: { offsite: ["default/web"] } }} onStarted={none} />);
    expect(screen.getByText("Used by default/web")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Delete offsite" }));
    expect(screen.getByRole("button", { name: "Delete offsite" })).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    expect(screen.getByLabelText("Name")).toHaveAttribute("readonly");
  });

  it("saves a saved target's new key at once and says when the store refuses it", async () => {
    const user = userEvent.setup({ delay: null });
    const store = vi
      .spyOn(api, "storeCredential")
      .mockResolvedValue({ purpose: "backup", set: true, canChange: true, refused: true });
    const status = statusOf({ ...minimalSettings, backupTargets: [offsite] });
    render(
      <BackupTargetsSection
        status={{ ...status, targetKeys: { offsite: { set: true, old: ["default/web"] } } }}
        onStarted={none}
      />,
    );
    expect(screen.getByText("Key set. Old key: default/web")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.click(screen.getByRole("button", { name: "Replace" }));
    await user.type(screen.getByLabelText("Access key ID"), "id");
    expect(screen.getByRole("button", { name: "Update target" })).toHaveAttribute("aria-disabled", "true");
    await user.type(screen.getByLabelText("Secret access key"), "secret");
    await user.click(screen.getByRole("button", { name: "Update target" }));
    expect(store).toHaveBeenCalledWith(
      "backup",
      { values: { accessKeyID: "id", secretAccessKey: "secret" } },
      { target: "offsite" },
    );
    await expect(screen.findByText("Saved. The store refused the key for offsite")).resolves.toBeVisible();
    expect(screen.queryByRole("button", { name: "Apply" })).not.toBeInTheDocument();
  });

  it("shows why Apply is off while the management cluster cannot apply", async () => {
    const user = userEvent.setup({ delay: null });
    render(
      <BackupTargetsSection
        status={statusOf({ ...minimalSettings, backupTargets: [offsite] }, "A run is going on.")}
        onStarted={none}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Delete offsite" }));
    expect(screen.getByRole("button", { name: "Apply" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("A run is going on.")).toBeVisible();
  });
});

describe("identity providers section", () => {
  it("offers no Apply until the list has changed", async () => {
    const user = userEvent.setup({ delay: null });
    render(
      <IdentityProvidersSection status={statusOf({ ...minimalSettings, clusterOIDC: [provider] })} onStarted={none} />,
    );
    expect(screen.queryByRole("button", { name: "Apply" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Remove identity provider 1" }));
    expect(screen.getByRole("button", { name: "Apply" })).toBeEnabled();
  });
});
