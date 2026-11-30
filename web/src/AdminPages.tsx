import type { JSX } from "react";

import { ApplianceActivity } from "./Activity";
import type { AdminView } from "./admin-views";
import { AppliancePage } from "./AppliancePage";
import { reasonOf } from "./blocked";
import { SharedDNS01 } from "./Certificates";
import { InterfaceCertificate } from "./InterfaceCertificate";
import { ManagementBackups } from "./ManagementBackups";
import { ManagementHealthCard } from "./ManagementHealth";
import { Notifications } from "./Notifications";
import { DangerZone } from "./RemoveManagement";
import { RunsProgress } from "./RunPage";
import { ManagementCluster } from "./Setup";
import { Templates } from "./Templates";
import type { SetupStatus } from "./types";

/** AdminPage is one page of Administration. */
export function AdminPage({
  view,
  status,
  running,
  reload,
  onSetupChanged,
}: {
  view: AdminView;
  status: SetupStatus;
  running: boolean;
  reload: () => Promise<void>;
  onSetupChanged: () => void;
}): JSX.Element {
  switch (view) {
    case "": {
      return <AppliancePage status={status} running={running} onChanged={onSetupChanged} />;
    }
    case "backups": {
      return (
        <section className="panel">
          <ManagementBackups blocked={status.blocked} />
        </section>
      );
    }
    case "templates": {
      return (
        <section className="panel">
          <Templates />
        </section>
      );
    }
    case "activity": {
      return (
        <section className="panel">
          <ApplianceActivity />
        </section>
      );
    }
    case "certificates": {
      return (
        <section className="panel">
          <InterfaceCertificate onChanged={onSetupChanged} />
          <SharedDNS01 />
        </section>
      );
    }
    case "notifications": {
      return (
        <section className="panel">
          <Notifications />
        </section>
      );
    }
    case "management": {
      break;
    }
  }
  return (
    <>
      {!running && <RunsProgress kind="management-cluster" />}
      {status.ready && !running && (
        <section className="panel">
          <ManagementHealthCard />
        </section>
      )}
      <ManagementCluster status={status} reload={reload} />
      <DangerZone
        running={running}
        why={reasonOf(status.blocked, "remove")}
        onStarted={() => {
          void reload();
        }}
      />
    </>
  );
}
