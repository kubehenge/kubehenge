import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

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
    await user.click(screen.getByRole("button", { name: "Discard" }));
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
