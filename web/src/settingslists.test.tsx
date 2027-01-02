import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactElement } from "react";
import { describe, expect, it, vi } from "vitest";

import { api } from "./api";
import { fakeServer } from "./fake-server";
import { PlanScope } from "./ManagementPlan";
import { minimalSettings, offered } from "./settings-fixture";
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

const planned = (section: ReactElement<{ status: SetupStatus }>) =>
  render(
    <StatePassphrase value={false}>
      <PlanScope status={section.props.status} reload={() => Promise.resolve()}>
        {section}
      </PlanScope>
    </StatePassphrase>,
  );

const review = async (user: ReturnType<typeof userEvent.setup>): Promise<void> => {
  await user.click(screen.getByRole("button", { name: "Review plan" }));
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Apply" }));
};

const job = { user: "root@pam", kind: "apply", started: new Date().toISOString(), state: "running" };

const newest = (settings: ManagementSettings) =>
  fakeServer({
    ...offered,
    "GET /api/setup": { body: { appliance: true, ready: true, allowed: true, settings, settingsStamp: "b" } },
    "POST /api/setup": { status: 202, body: job },
  });

async function deleteAndApply(shown: ManagementSettings): Promise<ReturnType<typeof userEvent.setup>> {
  const user = userEvent.setup({ delay: null });
  planned(<BackupTargetsSection status={statusOf(shown)} onStarted={none} />);
  await user.click(screen.getByRole("button", { name: "Delete offsite" }));
  await review(user);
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
    expect(sent?.body).toMatchObject({ settings: { ...minimalSettings, mtu: 1450 }, passphrase: "" });
    expect(sent?.headers.get("X-Kubehenge-Settings")).toBe("b");
  });

  it("takes over a target someone else added, without asking", async () => {
    const calls = newest({ ...shown, backupTargets: [offsite, onsite] });
    await deleteAndApply(shown);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.findLast((c) => c.key === "POST /api/setup")?.body).toMatchObject({
      settings: { ...minimalSettings, backupTargets: [onsite] },
      passphrase: "",
    });
  });

  it("shows what is saved when someone removed an edited target, and takes that on request", async () => {
    const calls = fakeServer({
      ...offered,
      "GET /api/setup": {
        body: { appliance: true, ready: true, allowed: true, settings: minimalSettings, settingsStamp: "b" },
      },
    });
    const user = userEvent.setup({ delay: null });
    planned(<BackupTargetsSection status={statusOf(shown)} onStarted={none} />);
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.type(screen.getByLabelText("Bucket"), "-new");
    await user.click(screen.getByRole("button", { name: "Add to plan" }));
    await review(user);
    await expect(screen.findAllByText("Changed to None meanwhile")).resolves.not.toHaveLength(0);
    expect(calls.map((c) => c.key)).not.toContain("POST /api/setup");
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Use None" }));
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
    expect(screen.queryByText("offsite: backups-new at AWS S3")).not.toBeInTheDocument();
  });
});

describe("backup targets section", () => {
  it("offers no Apply until the list has changed", async () => {
    const user = userEvent.setup({ delay: null });
    planned(
      <BackupTargetsSection status={statusOf({ ...minimalSettings, backupTargets: [offsite] })} onStarted={none} />,
    );
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Delete offsite" }));
    expect(screen.getByRole("button", { name: "Review plan" })).toBeEnabled();
  });

  it("keeps an edited target listed and saves it only as the list shows it", async () => {
    const user = userEvent.setup({ delay: null });
    planned(
      <BackupTargetsSection status={statusOf({ ...minimalSettings, backupTargets: [offsite] })} onStarted={none} />,
    );
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.type(screen.getByLabelText("Bucket"), "-new");
    expect(screen.getByText("offsite: backups at AWS S3")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.type(screen.getByLabelText("Bucket"), "-new");
    await user.click(screen.getByRole("button", { name: "Add to plan" }));
    expect(screen.getByText("offsite: backups-new at AWS S3")).toBeVisible();
    expect(screen.getByRole("button", { name: "Review plan" })).toBeEnabled();
  });

  it("keeps a target in use and names what uses it", async () => {
    const user = userEvent.setup({ delay: null });
    const status = statusOf({ ...minimalSettings, backupTargets: [offsite] });
    planned(
      <BackupTargetsSection status={{ ...status, targetUsers: { offsite: ["default/web"] } }} onStarted={none} />,
    );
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
    planned(
      <BackupTargetsSection
        status={{ ...status, targetKeys: { offsite: { set: true, old: ["default/web"] } } }}
        onStarted={none}
      />,
    );
    expect(screen.getByText("Key set. Old key: default/web")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.click(screen.getByRole("button", { name: "Replace" }));
    await user.type(screen.getByLabelText("Access key ID"), "id");
    expect(screen.getByRole("button", { name: "Save key" })).toHaveAttribute("aria-disabled", "true");
    await user.type(screen.getByLabelText("Secret access key"), "secret");
    await user.click(screen.getByRole("button", { name: "Save key" }));
    expect(store).toHaveBeenCalledWith(
      "backup",
      { values: { accessKeyID: "id", secretAccessKey: "secret" } },
      { target: "offsite" },
    );
    await expect(screen.findByText("Saved. The store refused the key for offsite")).resolves.toBeVisible();
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
  });

  it("adds a new key to the plan when the target changes with it", async () => {
    const user = userEvent.setup({ delay: null });
    const store = vi.spyOn(api, "storeCredential");
    const status = statusOf({ ...minimalSettings, backupTargets: [offsite] });
    planned(<BackupTargetsSection status={{ ...status, targetKeys: { offsite: { set: true } } }} onStarted={none} />);
    await user.click(screen.getByRole("button", { name: "Edit offsite" }));
    await user.click(screen.getByRole("button", { name: "Replace" }));
    await user.type(screen.getByLabelText("Access key ID"), "id");
    await user.type(screen.getByLabelText("Secret access key"), "secret");
    await user.type(screen.getByLabelText("Bucket"), "-new");
    await user.click(screen.getByRole("button", { name: "Add to plan" }));
    expect(store).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Review plan" })).toBeEnabled();
  });

  it("shows why Apply is off while the management cluster cannot apply", async () => {
    const user = userEvent.setup({ delay: null });
    planned(
      <BackupTargetsSection
        status={statusOf({ ...minimalSettings, backupTargets: [offsite] }, "A run is going on.")}
        onStarted={none}
      />,
    );
    await user.click(screen.getByRole("button", { name: "Delete offsite" }));
    expect(screen.getByRole("button", { name: "Review plan" })).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("A run is going on.")).toBeVisible();
  });
});

describe("identity providers section", () => {
  it("offers no Apply until the list has changed", async () => {
    const user = userEvent.setup({ delay: null });
    planned(<IdentityProvidersSection status={statusOf({ ...minimalSettings, clusterOIDC: [provider] })} />);
    expect(screen.queryByRole("button", { name: "Review plan" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Remove identity provider 1" }));
    expect(screen.getByRole("button", { name: "Review plan" })).toBeEnabled();
  });
});
