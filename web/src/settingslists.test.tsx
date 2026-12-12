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
