import { useEffect, useState, type JSX, type ReactNode } from "react";

import { targetKeyAnchor } from "./admin-views";
import { api } from "./api";
import { BackupTargets, cleanTargets, targetProblems, type TargetKeys } from "./BackupTargets";
import { blockOf, GateButton, Reason } from "./blocked";
import { sameValue, useDraft } from "./draft";
import { OIDCProviders, cleanProviders, oidcProblems } from "./OIDCProviders";
import { ApplyDialog } from "./Setup";
import type { BackupTarget, ManagementSettings, SetupStatus, TargetKeyChanges } from "./types";
import { ErrorBox, errorMessage, Theirs } from "./ui";

const without = (s: ManagementSettings, key: "backupTargets" | "clusterOIDC"): ManagementSettings => {
  const rest = { ...s };
  delete rest[key];
  return rest;
};

const listed = (list: BackupTarget[]): string => JSON.stringify(cleanTargets(list));

const named = (names: string[]): string => (names.length === 0 ? "None" : names.join(", "));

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
  theirs,
  children,
}: {
  id: string;
  title: string;
  status: SetupStatus;
  settings: ManagementSettings;
  merge: (newest: ManagementSettings) => ManagementSettings | undefined;
  problem: string | undefined;
  held?: boolean;
  unchanged: boolean;
  onStarted: () => void;
  targetKeys?: TargetKeyChanges | undefined;
  theirs: ReactNode;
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
      {!applying && theirs}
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
          {theirs}
        </ApplyDialog>
      )}
    </div>
  );
}

const withTargets = (s: ManagementSettings, list: BackupTarget[]): ManagementSettings =>
  list.length === 0 ? without(s, "backupTargets") : { ...s, backupTargets: list };

export function BackupTargetsSection({
  status,
  onStarted,
}: {
  status: SetupStatus;
  onStarted: () => void;
}): JSX.Element | null {
  const saved = status.settings;
  const [opened, setOpened] = useState(saved?.backupTargets ?? []);
  const [shownAgain, setShownAgain] = useState(0);
  const draft = useDraft({ targets: saved?.backupTargets ?? [] }, (v) => ({ targets: cleanTargets(v.targets) }));
  const { targets } = draft.values;
  const [editing, setEditing] = useState(false);
  const [pending, setPending] = useState<TargetKeyChanges>({});
  const [refused, setRefused] = useState<string>();
  const [error, setError] = useState<string>();
  const shown = saved !== undefined;
  useEffect(() => {
    if (shown && window.location.hash === `#${targetKeyAnchor}`) {
      document.querySelector(`#${targetKeyAnchor}`)?.scrollIntoView();
    }
  }, [shown]);
  if (saved === undefined) {
    return null;
  }
  if (
    !editing &&
    sameValue(cleanTargets(targets), cleanTargets(opened)) &&
    !sameValue(cleanTargets(opened), cleanTargets(saved.backupTargets ?? []))
  ) {
    setOpened(saved.backupTargets ?? []);
    setShownAgain((n) => n + 1);
    draft.reset();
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
  const { theirs } = draft;
  return (
    <ListSection
      id={targetKeyAnchor}
      title="Backup targets"
      status={status}
      settings={saved}
      merge={(newest) => {
        const merged = draft.check({ targets: newest.backupTargets ?? [] });
        return merged && withTargets(newest, merged.targets);
      }}
      theirs={
        <Theirs
          now={theirs.targets && named(theirs.targets.map((t) => t.name))}
          onUse={() => {
            draft.takeTheirs("targets");
            setOpened(theirs.targets ?? []);
            setShownAgain((n) => n + 1);
          }}
        />
      }
      problem={targetProblems(targets)[0]}
      unchanged={editing || (listed(targets) === listed(opened) && Object.keys(unapplied).length === 0)}
      targetKeys={Object.keys(unapplied).length === 0 ? undefined : unapplied}
      onStarted={() => {
        setPending({});
        setOpened(targets);
        draft.reset();
        onStarted();
      }}
    >
      <BackupTargets
        key={shownAgain}
        initial={opened}
        usedBy={status.targetUsers}
        keys={keys}
        onForm={setEditing}
        onChange={(list) => draft.set({ targets: list }, { targets: opened })}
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
  const [opened, setOpened] = useState(saved?.clusterOIDC ?? []);
  const [shownAgain, setShownAgain] = useState(0);
  const draft = useDraft({ providers: saved?.clusterOIDC ?? [] }, (v) => ({ providers: cleanProviders(v.providers) }));
  const { providers } = draft.values;
  const { theirs } = draft;
  if (saved === undefined) {
    return null;
  }
  if (
    sameValue(cleanProviders(providers), cleanProviders(opened)) &&
    !sameValue(cleanProviders(opened), cleanProviders(saved.clusterOIDC ?? []))
  ) {
    setOpened(saved.clusterOIDC ?? []);
    setShownAgain((n) => n + 1);
    draft.reset();
  }
  const cleaned = cleanProviders(providers);
  const put = (s: ManagementSettings, list: typeof cleaned): ManagementSettings =>
    list.length === 0 ? without(s, "clusterOIDC") : { ...s, clusterOIDC: list };
  return (
    <ListSection
      id="identity-providers"
      title="Identity providers"
      status={status}
      settings={saved}
      merge={(newest) => {
        const merged = draft.check({ providers: newest.clusterOIDC ?? [] });
        return merged && put(newest, merged.providers);
      }}
      theirs={
        <Theirs
          now={theirs.providers && named(theirs.providers.map((p) => p.issuerURL))}
          onUse={() => {
            draft.takeTheirs("providers");
            setOpened(theirs.providers ?? []);
            setShownAgain((n) => n + 1);
          }}
        />
      }
      problem={oidcProblems(providers)[0]}
      held={providers.some((p) => p.issuerURL === "" && p.clientID === "" && Object.keys(p).length === 2)}
      unchanged={sameValue(cleaned, cleanProviders(opened))}
      onStarted={() => {
        setOpened(providers);
        draft.reset();
        onStarted();
      }}
    >
      <OIDCProviders
        key={shownAgain}
        initial={opened}
        onChange={(list) => draft.set({ providers: list }, { providers: opened })}
      />
    </ListSection>
  );
}
