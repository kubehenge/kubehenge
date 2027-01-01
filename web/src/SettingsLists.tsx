import { useEffect, useState, type JSX, type ReactNode } from "react";

import { targetKeyAnchor } from "./admin-views";
import { api } from "./api";
import { BackupTargets, cleanTargets, targetProblems, type TargetKeys } from "./BackupTargets";
import { Clashes, usePlan } from "./ManagementPlan";
import { OIDCProviders, oidcProblems } from "./OIDCProviders";
import { typedInto, type Plan } from "./plan";
import { usePlanStore, writePlan } from "./plan-store";
import { formOf, type SetupForm } from "./setup-form";
import type { SetupStatus, TargetKeyChanges } from "./types";
import { ErrorBox, errorMessage } from "./ui";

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
  list,
  problem,
  children,
}: {
  id: string;
  title: string;
  list: "backupTargets" | "clusterOIDC";
  problem: string | undefined;
  children: ReactNode;
}): JSX.Element {
  const planning = usePlan();
  useEffect(() => {
    if (window.location.hash === `#${id}`) {
      document.querySelector(`#${id}`)?.scrollIntoView();
    }
  }, [id]);
  return (
    <div className="box setup-manage" id={id}>
      <h3>{title}</h3>
      {planning !== undefined && <Clashes planning={planning} keys={[list]} />}
      {children}
      {problem !== undefined && <p className="muted">{problem}</p>}
    </div>
  );
}

const put = (status: SetupStatus, update: (f: SetupForm) => SetupForm): ((plan: Plan) => Plan) => {
  const form = formOf(status.settings, status.etcdRestoreLeftOff);
  return (plan) => typedInto(plan, { form, settings: status.settings }, update);
};

function useShown(plan: Plan, status: SetupStatus, held: boolean): string {
  const now = `${plan.rev ?? 0}:${status.settingsStamp ?? ""}`;
  const [shown, setShown] = useState(now);
  if (!held && shown !== now) {
    setShown(now);
  }
  return shown;
}

export function BackupTargetsSection({
  status,
  onStarted,
}: {
  status: SetupStatus;
  onStarted: () => void;
}): JSX.Element | null {
  const saved = status.settings;
  const plan = usePlanStore();
  const [editing, setEditing] = useState(false);
  const shown = useShown(plan, status, editing);
  const [refused, setRefused] = useState<string>();
  const [error, setError] = useState<string>();
  if (saved === undefined) {
    return null;
  }
  const stored = cleanTargets(saved.backupTargets ?? []);
  const targets = plan.typed.backupTargets ?? stored;
  const store = async (changes: TargetKeyChanges): Promise<void> => {
    setError(undefined);
    setRefused(undefined);
    try {
      const answers = await Promise.all(Object.entries(changes).map(async ([name, values]) => storeKey(name, values)));
      setRefused(answers.find((name) => name !== ""));
      writePlan((p) => ({ ...p, keys: {} }));
    } catch (err) {
      setError(errorMessage(err));
    }
    onStarted();
  };
  const unchanged = (list: typeof targets): boolean => JSON.stringify(cleanTargets(list)) === JSON.stringify(stored);
  const keys: TargetKeys = {
    state: status.targetKeys ?? {},
    pending: plan.keys,
    change: (name, values, list) => {
      const changed = { ...plan.keys, [name]: values };
      writePlan((p) => ({ ...p, keys: changed, opened: p.opened ?? saved }));
      if (unchanged(list)) {
        void store(changed);
      }
    },
  };
  return (
    <ListSection id={targetKeyAnchor} title="Backup targets" list="backupTargets" problem={targetProblems(targets)[0]}>
      <BackupTargets
        key={shown}
        initial={targets}
        usedBy={status.targetUsers}
        keys={keys}
        planned
        onForm={setEditing}
        onChange={(list) => writePlan(put(status, (f) => ({ ...f, backupTargets: unchanged(list) ? stored : list })))}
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

export function IdentityProvidersSection({ status }: { status: SetupStatus }): JSX.Element | null {
  const saved = status.settings;
  const plan = usePlanStore();
  const shown = useShown(plan, status, false);
  if (saved === undefined) {
    return null;
  }
  const providers = plan.typed.clusterOIDC ?? saved.clusterOIDC ?? [];
  const blank = providers.some((p) => p.issuerURL === "" && p.clientID === "" && Object.keys(p).length === 2);
  return (
    <ListSection
      id="identity-providers"
      title="Identity providers"
      list="clusterOIDC"
      problem={blank ? undefined : oidcProblems(providers)[0]}
    >
      <OIDCProviders
        key={shown}
        initial={providers}
        onChange={(list) => writePlan(put(status, (f) => ({ ...f, clusterOIDC: list })))}
      />
    </ListSection>
  );
}
