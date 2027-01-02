import type { JSX } from "react";

import { AccessRights, SignInTimes } from "./AccessPage";
import { ApplianceActivity } from "./Activity";
import { adminPath, type AdminView } from "./admin-views";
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
import { Link, navigate } from "./router";
import { RunsProgress } from "./RunPage";
import { CertificateCheck, SettingsFacts } from "./SettingsFacts";
import { BackupTargetsSection, IdentityProvidersSection } from "./SettingsLists";
import { ManagementCluster, extraNamespaceRows, managementRows, pageRows, settingRows } from "./Setup";
import { RequirePassphrase } from "./StatePassphrase";
import { Templates } from "./Templates";
import type { SetupStatus } from "./types";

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
            box="available"
          />
          <SettingsFacts
            status={status}
            title="Cluster options"
            rows={settingRows(status, pageRows.proxmoxOptions)}
            box="options"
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
            box="naming"
          />
          <SettingsFacts status={status} title="Proxy" rows={settingRows(status, pageRows.proxy)} box="proxy" />
          <SettingsFacts status={status} title="Mirrors" rows={settingRows(status, pageRows.mirrors)} box="mirrors" />
          <div className="box">
            <Link to={`${adminPath("certificates")}#site-ca`}>Site CA</Link>
          </div>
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
              box="headlamp"
            />
          </section>
          {status.settings !== undefined && (
            <section className="panel">
              <IdentityProvidersSection status={status} />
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
            box="restores"
          />
        </section>
      );
    }
    case "templates": {
      return (
        <section className="panel wide">
          <RunsProgress kind="template" />
          <Templates status={status} />
          <SettingsFacts
            status={status}
            title="Build settings"
            rows={settingRows(status, pageRows.templates)}
            box="refresh"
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
            box="activity"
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
            box="site-ca"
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
  return <ManagementPage status={status} running={running} reload={reload} onSetupChanged={onSetupChanged} />;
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
  return (
    <>
      {!running && <RunsProgress kind="management-cluster" />}
      {status.ready && !running && (
        <section className="panel">
          <ManagementHealthCard applyOff={reasonOf(status.blocked, "apply") !== undefined} />
        </section>
      )}
      <ManagementCluster status={status} reload={reload} />
      {status.settings !== undefined && !running && (
        <section className="panel">
          <SettingsFacts status={status} title="Placement" rows={managementRows(status, "placement")} box="placement" />
          <SettingsFacts status={status} title="Network" rows={managementRows(status, "addresses")} box="addresses" />
        </section>
      )}
      {(status.ready || status.settings !== undefined) && (
        <section className="panel">
          <Credentials running={running} />
          <RequirePassphrase status={status} running={running} onChanged={onSetupChanged} />
        </section>
      )}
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
