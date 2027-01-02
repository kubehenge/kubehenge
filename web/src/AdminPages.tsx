import type { JSX } from "react";

import { AccessRights, SignInTimes } from "./AccessPage";
import { ApplianceActivity } from "./Activity";
import { adminPath, managementEditPath, type AdminView } from "./admin-views";
import { ApiTokens } from "./ApiTokens";
import { ApplianceUpgrades } from "./ApplianceUpgrades";
import { reasonOf } from "./blocked";
import { SharedDNS01 } from "./Certificates";
import { Credentials } from "./Credentials";
import { InterfaceCertificate } from "./InterfaceCertificate";
import { ManagementBackups } from "./ManagementBackups";
import { ManagementHealthCard } from "./ManagementHealth";
import { Notifications } from "./Notifications";
import { Plugins } from "./Plugins";
import { DangerZone } from "./RemoveManagement";
import { navigate } from "./router";
import { RunsProgress } from "./RunPage";
import { CertificateCheck, SettingsFacts } from "./SettingsFacts";
import { BackupTargetsSection, IdentityProvidersSection } from "./SettingsLists";
import { ManagementCluster, extraNamespaceRows, pageRows, settingRows } from "./Setup";
import { RequirePassphrase } from "./StatePassphrase";
import { Templates } from "./Templates";
import type { SetupStatus } from "./types";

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
    case "updates": {
      return (
        <section className="panel appliance-grid">
          <ApplianceUpgrades />
        </section>
      );
    }
    case "plugins": {
      return (
        <section className="panel">
          <Plugins />
        </section>
      );
    }
    case "proxmox": {
      return (
        <section className="panel">
          <SettingsFacts
            status={status}
            title="Available to clusters"
            rows={settingRows(status, pageRows.proxmoxChoices)}
            section="Clusters"
          />
          <SettingsFacts
            status={status}
            title="Cluster options"
            rows={settingRows(status, pageRows.proxmoxOptions)}
            section="Clusters"
          />
          <CertificateCheck status={status} />
        </section>
      );
    }
    case "network": {
      if (status.settings === undefined) {
        return <NoSettings status={status} />;
      }
      return (
        <section className="panel">
          <SettingsFacts
            status={status}
            title="DNS and time"
            rows={settingRows(status, pageRows.naming)}
            section="Network"
          />
          <SettingsFacts
            status={status}
            title="Company network"
            rows={settingRows(status, [...pageRows.company, ...pageRows.certificates])}
            section="Network"
          />
        </section>
      );
    }
    case "access": {
      return (
        <>
          <section className="panel">
            <SignInTimes status={status} />
            <SettingsFacts
              status={status}
              title="In clusters"
              rows={[...settingRows(status, pageRows.headlamp), ...extraNamespaceRows(status)]}
              section="Services"
            />
          </section>
          {status.settings !== undefined && (
            <section className="panel">
              <IdentityProvidersSection
                status={status}
                onStarted={() => {
                  void reload();
                }}
              />
            </section>
          )}
          <section className="panel">
            <AccessRights />
          </section>
        </>
      );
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
            appliance={status.appliance}
          />
          <SettingsFacts
            status={status}
            title="etcd in clusters"
            rows={settingRows(status, pageRows.restores)}
            section="Services"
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
          <SettingsFacts
            status={status}
            title="Build settings"
            rows={settingRows(status, pageRows.templates)}
            section="Clusters"
          />
        </section>
      );
    }
    case "activity": {
      return (
        <section className="panel wide">
          <ApplianceActivity />
          <SettingsFacts
            status={status}
            title="Recorded"
            rows={settingRows(status, pageRows.activity)}
            section="Clusters"
          />
        </section>
      );
    }
    case "certificates": {
      return (
        <section className="panel">
          <InterfaceCertificate onChanged={onSetupChanged} />
          <SharedDNS01 />
          <SettingsFacts
            status={status}
            title="Trusted by clusters"
            rows={settingRows(status, pageRows.certificates)}
            section="Network"
          />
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

function NoSettings({ status }: { status: SetupStatus }): JSX.Element {
  return (
    <section className="panel">
      <div className="box">
        <p className="muted">{status.ready ? "No saved settings" : "No management cluster yet"}</p>
        <div className="actions">
          <button type="button" onClick={() => navigate(adminPath("management"))}>
            Set up
          </button>
        </div>
      </div>
    </section>
  );
}

const setEditing = (on: boolean): void => navigate(on ? managementEditPath : adminPath("management"));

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
