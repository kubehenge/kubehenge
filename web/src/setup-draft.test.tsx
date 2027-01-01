import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { JSX } from "react";
import { describe, expect, it } from "vitest";

import { fakeServer } from "./fake-server";
import { useSetupDraft } from "./setup-draft";
import { AddressFields } from "./setup-fields-addresses";
import { DnsFields } from "./setup-fields-network";
import type { SetupStatus } from "./types";

const status: SetupStatus = { appliance: true, ready: false, allowed: true };

function TwoPages(): JSX.Element {
  const draft = useSetupDraft(status, true);
  return (
    <>
      <section aria-label="Management cluster">
        <AddressFields draft={draft} />
      </section>
      <section aria-label="Network">
        <DnsFields draft={draft} />
      </section>
    </>
  );
}

describe("one setup draft on two pages", () => {
  it("judges a field on one page against a field on the other", async () => {
    fakeServer({ "GET /api/proxmox/nodes": { body: [] }, "GET /api/proxmox/storages": { body: [] } });
    const user = userEvent.setup();
    render(<TwoPages />);
    const management = within(screen.getByRole("region", { name: "Management cluster" }));
    const network = within(screen.getByRole("region", { name: "Network" }));

    await user.type(network.getByLabelText("DNS servers"), "192.0.2.53");
    await user.selectOptions(management.getByLabelText("Address families"), "ipv6");

    expect(network.getByLabelText("DNS servers")).toHaveAccessibleDescription("Enter IPv6 addresses only.");
  });
});
