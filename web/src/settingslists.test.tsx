import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { api } from "./api";
import { minimalSettings } from "./settings-fixture";
import { BackupTargetsSection, IdentityProvidersSection } from "./SettingsLists";
import type { ManagementSettings, SetupStatus } from "./types";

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
