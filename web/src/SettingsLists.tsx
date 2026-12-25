import { useState, type JSX, type ReactNode } from "react";

import { BackupTargets, cleanTargets, targetProblems } from "./BackupTargets";
import { blockOf, GateButton, Reason } from "./blocked";
import { OIDCProviders, cleanProviders, oidcProblems } from "./OIDCProviders";
import { ApplyDialog } from "./Setup";
import type { ManagementSettings, SetupStatus } from "./types";

/** Without gives the settings with one list left out, as an empty list is saved. */
const without = (s: ManagementSettings, key: "backupTargets" | "clusterOIDC"): ManagementSettings => {
  const rest = { ...s };
  delete rest[key];
  return rest;
};

// ListSection is one list of the management cluster's settings, edited where it is shown. A change
// is an apply of the settings, so Apply waits for the reason that holds every apply.
function ListSection({
  id,
  title,
  status,
  next,
  problem,
  held = false,
  unchanged,
  onStarted,
  children,
}: {
  id: string;
  title: string;
  status: SetupStatus;
  next: ManagementSettings;
  problem: string | undefined;
  /** Apply is off without saying why while a new entry has nothing typed in it. */
  held?: boolean;
  unchanged: boolean;
  onStarted: () => void;
  children: ReactNode;
}): JSX.Element {
  const [applying, setApplying] = useState(false);
  const block = blockOf(status.blocked, "apply");
  let why = block;
  if (problem !== undefined && !held) {
    why = { why: problem };
  }
  return (
    <div className="box" id={id}>
      <h3>{title}</h3>
      {children}
      {!unchanged && (
        <div className="actions">
          <GateButton
            type="button"
            className="primary"
            disabled={held}
            reason={why?.why}
            onClick={() => setApplying(true)}
          >
            Apply
          </GateButton>
          <Reason block={why} />
        </div>
      )}
      {applying && (
        <ApplyDialog
          title={`Apply ${title.toLowerCase()}`}
          action="Apply"
          settings={next}
          busy={status.busyClusters}
          onClose={() => setApplying(false)}
          onStarted={() => {
            setApplying(false);
            onStarted();
          }}
        >
          <p>Saves the list and applies the management cluster. Clusters keep running.</p>
        </ApplyDialog>
      )}
    </div>
  );
}

/** BackupTargetsSection lists the S3 stores that etcd snapshots go to, and changes them. */
export function BackupTargetsSection({
  status,
  onStarted,
}: {
  status: SetupStatus;
  onStarted: () => void;
}): JSX.Element | null {
  const saved = status.settings;
  const [targets, setTargets] = useState(saved?.backupTargets ?? []);
  const [editing, setEditing] = useState(false);
  if (saved === undefined) {
    return null;
  }
  const cleaned = cleanTargets(targets);
  const next = cleaned.length === 0 ? without(saved, "backupTargets") : { ...saved, backupTargets: cleaned };
  return (
    <ListSection
      id="backup-targets"
      title="Backup targets"
      status={status}
      next={next}
      problem={targetProblems(targets)[0]}
      unchanged={editing || JSON.stringify(cleaned) === JSON.stringify(cleanTargets(saved.backupTargets ?? []))}
      onStarted={onStarted}
    >
      <BackupTargets initial={targets} usedBy={status.targetUsers} onForm={setEditing} onChange={setTargets} />
    </ListSection>
  );
}

/** IdentityProvidersSection lists the identity providers the clusters sign in with, and changes them. */
export function IdentityProvidersSection({
  status,
  onStarted,
}: {
  status: SetupStatus;
  onStarted: () => void;
}): JSX.Element | null {
  const saved = status.settings;
  const [providers, setProviders] = useState(saved?.clusterOIDC ?? []);
  if (saved === undefined) {
    return null;
  }
  const cleaned = cleanProviders(providers);
  const next = cleaned.length === 0 ? without(saved, "clusterOIDC") : { ...saved, clusterOIDC: cleaned };
  return (
    <ListSection
      id="identity-providers"
      title="Identity providers"
      status={status}
      next={next}
      problem={oidcProblems(providers)[0]}
      held={providers.some((p) => p.issuerURL === "" && p.clientID === "" && Object.keys(p).length === 2)}
      unchanged={JSON.stringify(cleaned) === JSON.stringify(cleanProviders(saved.clusterOIDC ?? []))}
      onStarted={onStarted}
    >
      <OIDCProviders initial={providers} onChange={setProviders} />
    </ListSection>
  );
}
