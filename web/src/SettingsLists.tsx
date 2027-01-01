import { useEffect, useState, type JSX, type ReactNode } from "react";

import { targetKeyAnchor } from "./admin-views";
import { api } from "./api";
import { BackupTargets, cleanTargets, targetProblems, type TargetKeys } from "./BackupTargets";
import { blockOf, GateButton, Reason } from "./blocked";
import { OIDCProviders, cleanProviders, oidcProblems } from "./OIDCProviders";
import { ApplyDialog } from "./Setup";
import type { BackupTarget, ManagementSettings, SetupStatus, TargetKeyChanges } from "./types";
import { ErrorBox, errorMessage, useUnchangedSince } from "./ui";

const without = (s: ManagementSettings, key: "backupTargets" | "clusterOIDC"): ManagementSettings => {
  const rest = { ...s };
  delete rest[key];
  return rest;
};

const listed = (list: BackupTarget[]): string => JSON.stringify(cleanTargets(list));

async function storeKey(name: string, values: TargetKeyChanges[string]): Promise<string> {
  if (values === null) {
    await api.removeCredential("backup", undefined, name);
    return "";
  }
  const stored = await api.storeCredential("backup", { values }, { target: name });
  return stored.refused === true ? name : "";
}

function ListSection({
  id,
  title,
  status,
  settings,
  merge,
  problem,
  held = false,
  unchanged,
  onStarted,
  targetKeys,
  children,
}: {
  id: string;
  title: string;
  status: SetupStatus;
  settings: ManagementSettings;
  merge: (newest: ManagementSettings) => ManagementSettings;
  problem: string | undefined;
  held?: boolean;
  unchanged: boolean;
  onStarted: () => void;
  targetKeys?: TargetKeyChanges | undefined;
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
          settings={settings}
          merge={merge}
          busy={status.busyClusters}
          targetKeys={targetKeys}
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
  const [pending, setPending] = useState<TargetKeyChanges>({});
  const [refused, setRefused] = useState<string>();
  const [error, setError] = useState<string>();
  const unchangedSince = useUnchangedSince(
    cleanTargets(saved?.backupTargets ?? []),
    "Backup targets changed meanwhile. Apply again to keep yours.",
  );
  const shown = saved !== undefined;
  useEffect(() => {
    if (shown && window.location.hash === `#${targetKeyAnchor}`) {
      document.querySelector(`#${targetKeyAnchor}`)?.scrollIntoView();
    }
  }, [shown]);
  if (saved === undefined) {
    return null;
  }
  const cleaned = cleanTargets(targets);
  const store = async (changes: TargetKeyChanges): Promise<void> => {
    setError(undefined);
    setRefused(undefined);
    try {
      const answers = await Promise.all(Object.entries(changes).map(async ([name, values]) => storeKey(name, values)));
      setRefused(answers.find((name) => name !== ""));
      setPending({});
    } catch (err) {
      setError(errorMessage(err));
    }
    onStarted();
  };
  const keys: TargetKeys = {
    state: status.targetKeys ?? {},
    pending,
    change: (name, values, list) => {
      const changes = { ...pending, [name]: values };
      setPending(changes);
      if (listed(list) === listed(saved.backupTargets ?? [])) {
        void store(changes);
      }
    },
  };
  const unapplied = Object.fromEntries(Object.entries(pending).filter(([n]) => cleaned.some((t) => t.name === n)));
  const put = (s: ManagementSettings): ManagementSettings =>
    cleaned.length === 0 ? without(s, "backupTargets") : { ...s, backupTargets: cleaned };
  return (
    <ListSection
      id={targetKeyAnchor}
      title="Backup targets"
      status={status}
      settings={saved}
      merge={(newest) => {
        unchangedSince(cleanTargets(newest.backupTargets ?? []), cleaned);
        return put(newest);
      }}
      problem={targetProblems(targets)[0]}
      unchanged={
        editing || (listed(targets) === listed(saved.backupTargets ?? []) && Object.keys(unapplied).length === 0)
      }
      targetKeys={Object.keys(unapplied).length === 0 ? undefined : unapplied}
      onStarted={() => {
        setPending({});
        onStarted();
      }}
    >
      <BackupTargets
        initial={targets}
        usedBy={status.targetUsers}
        keys={keys}
        onForm={setEditing}
        onChange={setTargets}
      />
      {refused !== undefined && (
        <p>
          <output>Saved. The store refused the key for {refused}</output>
        </p>
      )}
      <ErrorBox message={error} />
    </ListSection>
  );
}

export function IdentityProvidersSection({
  status,
  onStarted,
}: {
  status: SetupStatus;
  onStarted: () => void;
}): JSX.Element | null {
  const saved = status.settings;
  const [providers, setProviders] = useState(saved?.clusterOIDC ?? []);
  const unchangedSince = useUnchangedSince(
    cleanProviders(saved?.clusterOIDC ?? []),
    "Identity providers changed meanwhile. Apply again to keep yours.",
  );
  if (saved === undefined) {
    return null;
  }
  const cleaned = cleanProviders(providers);
  const put = (s: ManagementSettings): ManagementSettings =>
    cleaned.length === 0 ? without(s, "clusterOIDC") : { ...s, clusterOIDC: cleaned };
  return (
    <ListSection
      id="identity-providers"
      title="Identity providers"
      status={status}
      settings={saved}
      merge={(newest) => {
        unchangedSince(cleanProviders(newest.clusterOIDC ?? []), cleaned);
        return put(newest);
      }}
      problem={oidcProblems(providers)[0]}
      held={providers.some((p) => p.issuerURL === "" && p.clientID === "" && Object.keys(p).length === 2)}
      unchanged={JSON.stringify(cleaned) === JSON.stringify(cleanProviders(saved.clusterOIDC ?? []))}
      onStarted={onStarted}
    >
      <OIDCProviders initial={providers} onChange={setProviders} />
    </ListSection>
  );
}
