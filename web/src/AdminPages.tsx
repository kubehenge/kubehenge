import type { JSX } from "react";

import { ApplianceActivity } from "./Activity";
import { adminPath, managementEditPath, type AdminView } from "./admin-views";
import { ApiTokens } from "./ApiTokens";
import { AppliancePage } from "./AppliancePage";
import { reasonOf } from "./blocked";
import { SharedDNS01 } from "./Certificates";
import { Credentials } from "./Credentials";
import { InterfaceCertificate } from "./InterfaceCertificate";
import { ManagementBackups } from "./ManagementBackups";
import { ManagementHealthCard } from "./ManagementHealth";
import { Notifications } from "./Notifications";
import { DangerZone } from "./RemoveManagement";
import { navigate } from "./router";
import { RunsProgress } from "./RunPage";
import { BackupTargetsSection, IdentityProvidersSection } from "./SettingsLists";
import { ManagementCluster } from "./Setup";
import { RequirePassphrase } from "./StatePassphrase";
import { Templates } from "./Templates";
import type { SetupStatus } from "./types";

/** AdminPage is one page of Administration. */
export function AdminPage({
  view,
  editing,
  status,
  running,
  reload,
  onSetupChanged,
}: {
  view: AdminView;
  editing: boolean;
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
            targetsEditor={
              <BackupTargetsSection
                status={status}
                onStarted={() => {
                  void reload();
                }}
              />
            }
            busy={status.busyClusters}
            keyTargets={status.ready ? (status.settings?.backupTargets ?? []).map((t) => t.name) : []}
          />
        </section>
      );
    }
    case "templates": {
      return (
        <section className="panel wide">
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
        <section className="panel wide">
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
    case "tokens": {
      return <ApiTokens embedded />;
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
    <ManagementPage
      status={status}
      editing={editing}
      running={running}
      reload={reload}
      onSetupChanged={onSetupChanged}
    />
  );
}

const setEditing = (on: boolean): void => navigate(on ? managementEditPath : adminPath("management"));

// ManagementPage is the management cluster: its health, its settings, its admin credentials and its removal.
// Editing the settings is a view of its own, so the form is not under the health.
function ManagementPage({
  status,
  editing,
  running,
  reload,
  onSetupChanged,
}: {
  status: SetupStatus;
  editing: boolean;
  running: boolean;
  reload: () => Promise<void>;
  onSetupChanged: () => void;
}): JSX.Element {
  return (
    <>
      {!running && !editing && <RunsProgress kind="management-cluster" />}
      {!editing && status.ready && !running && (
        <section className="panel">
          <ManagementHealthCard applyOff={reasonOf(status.blocked, "apply") !== undefined} />
        </section>
      )}
      <ManagementCluster status={status} reload={reload} editing={editing} onEditing={setEditing} />
      {!editing && (status.ready || status.settings !== undefined) && (
        <section className="panel">
          <Credentials running={running} />
          <RequirePassphrase status={status} running={running} onChanged={onSetupChanged} />
        </section>
      )}
      {!editing && status.settings !== undefined && (
        <section className="panel">
          <IdentityProvidersSection
            status={status}
            onStarted={() => {
              void reload();
            }}
          />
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
