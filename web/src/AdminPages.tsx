import { useState, type JSX } from "react";

import { ApplianceActivity } from "./Activity";
import type { AdminView } from "./admin-views";
import { AppliancePage } from "./AppliancePage";
import { reasonOf } from "./blocked";
import { SharedDNS01 } from "./Certificates";
import { Credentials } from "./Credentials";
import { InterfaceCertificate } from "./InterfaceCertificate";
import { ManagementBackups } from "./ManagementBackups";
import { ManagementHealthCard } from "./ManagementHealth";
import { Notifications } from "./Notifications";
import { DangerZone } from "./RemoveManagement";
import { RunsProgress } from "./RunPage";
import { ManagementCluster } from "./Setup";
import { RequirePassphrase } from "./StatePassphrase";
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
      return <AppliancePage status={status} />;
    }
    case "backups": {
      return (
        <section className="panel">
          <ManagementBackups
            blocked={status.blocked}
            busy={status.busyClusters}
            sharedKey={status.ready && (status.settings?.backupTargets ?? []).length > 0}
          />
        </section>
      );
    }
    case "templates": {
      return (
        <section className="panel">
          <RunsProgress kind="template" />
          <Templates
            status={status}
            onStarted={() => {
              void reload();
            }}
          />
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
  return <ManagementPage status={status} running={running} reload={reload} onSetupChanged={onSetupChanged} />;
}

// ManagementPage is the management cluster: its health, its settings, its admin credentials and its removal.
// Editing the settings is a view of its own, so the form is not under the health.
function ManagementPage({
  status,
  running,
  reload,
  onSetupChanged,
}: {
  status: SetupStatus;
  running: boolean;
  reload: () => Promise<void>;
  onSetupChanged: () => void;
}): JSX.Element {
  const [editing, setEditing] = useState(false);
  return (
    <>
      {!running && !editing && <RunsProgress kind="management-cluster" />}
      {!editing && status.ready && !running && (
        <section className="panel">
          <ManagementHealthCard />
        </section>
      )}
      <ManagementCluster status={status} reload={reload} editing={editing} onEditing={setEditing} />
      {!editing && (status.ready || status.settings !== undefined) && (
        <section className="panel appliance-grid">
          <Credentials running={running} />
          <RequirePassphrase status={status} running={running} onChanged={onSetupChanged} />
        </section>
      )}
      {!editing && (
        <DangerZone
          running={running}
          why={reasonOf(status.blocked, "remove")}
          onStarted={() => {
            void reload();
          }}
        />
      )}
    </>
  );
}
