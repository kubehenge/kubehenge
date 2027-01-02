import { createContext, useContext, useEffect, useState, type JSX, type ReactNode } from "react";
import { createPortal } from "react-dom";

import { adminPath, adminViews, type AdminView } from "./admin-views";
import { api, sendAgain } from "./api";
import { blockOf, GateButton, Reason, Submit } from "./blocked";
import { settingsApplied } from "./consequences";
import {
  changes as listChanges,
  nowText,
  retype,
  retyped,
  settingFacts,
  settingHome,
  settingKeys,
  without,
  type Change,
  type Plan,
  type SettingKey,
} from "./plan";
import { discardPlan, readPlan, settlePlan, usePlanStore, writePlan } from "./plan-store";
import { DockContext, Link, navigate } from "./router";
import { ApplyDialog, BusyClusters, PreflightFindings } from "./Setup";
import { useSetupDraft, type SetupDraft } from "./setup-draft";
import { AddressFields } from "./setup-fields-addresses";
import { AuditLogChoice, RefreshChoice } from "./setup-fields-clusters";
import { MirrorFields, ProxyFields, SiteCAField, TimeZoneField } from "./setup-fields-company";
import { AdvancedFields, DnsFields, LinkFields, NameFields } from "./setup-fields-network";
import { PlacementFields } from "./setup-fields-placement";
import {
  BootLogsChoice,
  HAChoice,
  HARulesChoice,
  SysAuditChoice,
  VMIDRangeField,
  WorkloadChoices,
} from "./setup-fields-proxmox";
import { EtcdRestoreChoice, EtcdRestoreConfirm, HeadlampActionsChoice, HeadlampChoice } from "./setup-fields-services";
import { allSetupSteps, firstSentence, formOf, switchedBackOn } from "./setup-form";
import type { SetupStatus, TargetKeyChanges } from "./types";
import {
  Dialog,
  ErrorBox,
  errorMessage,
  Field,
  passphraseShort,
  settingsWrites,
  Theirs,
  useStatePassphrase,
  Clashed,
  Clashing,
} from "./ui";

interface Planning {
  status: SetupStatus;
  draft: SetupDraft;
  plan: Plan;
  changes: Change[];
  fixes: SettingKey[];
  edit: (editing: boolean) => void;
}

const Context = createContext<Planning | undefined>(undefined);

export const usePlan = (): Planning | undefined => useContext(Context);

const settingOf = (field: string): SettingKey | undefined =>
  field === "workload"
    ? "workloadDatastores"
    : settingKeys.find((k) => (settingFacts[k].fields as string[]).includes(field));

const boxPath = (key: SettingKey): string => `${adminPath(settingHome[key])}#${settingFacts[key].box}`;

const pageName = (view: AdminView): string => adminViews.find((v) => v.path === view)?.label ?? view;

export function PlanScope({
  status,
  reload,
  children,
}: {
  status: SetupStatus | undefined;
  reload: () => Promise<void>;
  children: ReactNode;
}): ReactNode {
  return status?.settings === undefined ? (
    children
  ) : (
    <Scope status={status} reload={reload}>
      {children}
    </Scope>
  );
}

function usePlanning(status: SetupStatus): Planning {
  const plan = usePlanStore();
  const [editing, setEditing] = useState(false);
  const draft = useSetupDraft(status, true, { plan, editing, write: writePlan });
  useEffect(() => {
    settlePlan(status);
  }, [status]);
  const saved = status.settings;
  const changes = saved === undefined ? [] : listChanges(saved, draft.effective, status.etcdRestoreLeftOff);
  const wrong = changes.length === 0 ? [] : Object.keys(draft.byField).filter((k) => k !== "passphrase");
  const fixes = [...new Set(wrong.flatMap((field) => settingOf(field) ?? []))];
  return { status, draft, plan, changes, fixes, edit: setEditing };
}

function Scope({
  status,
  reload,
  children,
}: {
  status: SetupStatus;
  reload: () => Promise<void>;
  children: ReactNode;
}): JSX.Element {
  const planning = usePlanning(status);
  return (
    <Context value={planning}>
      <Clashing value={clashesOf(planning)}>
        {children}
        <PlanBar planning={planning} reload={reload} />
      </Clashing>
    </Context>
  );
}

const fix = (planning: Planning): void => {
  const [first] = planning.fixes;
  if (first === undefined) {
    return;
  }
  planning.draft.attempt(allSetupSteps);
  navigate(boxPath(first));
  requestAnimationFrame(() =>
    document.querySelector<HTMLElement>(`#${settingFacts[first].box} [aria-invalid="true"]`)?.focus(),
  );
};

const applyBlocked = (status: SetupStatus): string | undefined =>
  status.job?.state === "running" ? "Available when the run ends" : blockOf(status.blocked, "apply")?.why;

const countText = (n: number): string => `${n} ${n === 1 ? "change" : "changes"}`;

function PlanBar({ planning, reload }: { planning: Planning; reload: () => Promise<void> }): JSX.Element | null {
  const { status, plan, changes, fixes } = planning;
  const [asked, setAsked] = useState<"review" | "discard" | "again">();
  const dock = useContext(DockContext);
  const lost = retyped(plan);
  const running = status.job?.state === "running";
  const planned = changes.length > 0 || lost.length > 0;
  const unapplied = !planned && !running && status.settingsUnapplied === true;
  const close = (): void => setAsked(undefined);
  const started = (): void => {
    close();
    void reload();
  };
  const dialogs = (
    <>
      {asked === "review" && <Review planning={planning} reload={reload} onClose={close} onStarted={started} />}
      {asked === "discard" && (
        <Dialog
          title="Discard plan"
          onClose={close}
          actions={
            <>
              <button type="button" onClick={close}>
                Keep
              </button>
              <button
                type="button"
                className="danger"
                onClick={() => {
                  discardPlan();
                  close();
                }}
              >
                Discard
              </button>
            </>
          }
        >
          <p>{countText(changes.length)} not applied yet.</p>
        </Dialog>
      )}
      {asked === "again" && status.settings !== undefined && (
        <ApplyDialog
          title="Apply settings again"
          action="Apply"
          settings={status.settings}
          busy={status.busyClusters}
          onClose={close}
          onStarted={started}
        >
          <p>{settingsApplied}</p>
        </ApplyDialog>
      )}
    </>
  );
  if (!planned && !unapplied) {
    return dialogs;
  }
  const bar = (
    <section className="staged" aria-label="Plan">
      <div className="staged-body">
        <strong>{planned ? countText(changes.length) : "Saved, not applied"}</strong>
        {fixes.length > 0 && (
          <button type="button" className="summary-link" onClick={() => fix(planning)}>
            {fixes.length} to fix
          </button>
        )}
        {lost.length > 0 && (
          <span className="staged-effect">
            {retype}: {lost.join(", ")}
          </span>
        )}
        {planned && !running && <Reason block={blockOf(status.blocked, "apply")} />}
      </div>
      <div className="staged-actions">
        {planned ? (
          <>
            <button type="button" onClick={() => setAsked("discard")}>
              Discard
            </button>
            <GateButton className="primary" reason={applyBlocked(status)} onClick={() => setAsked("review")}>
              Review plan
            </GateButton>
          </>
        ) : (
          <GateButton className="primary" reason={applyBlocked(status)} onClick={() => setAsked("again")}>
            Apply again
          </GateButton>
        )}
      </div>
    </section>
  );
  return (
    <>
      {dock === null ? bar : createPortal(bar, dock)}
      {dialogs}
    </>
  );
}

function reviewProblem(planning: Planning, short: boolean): string | undefined {
  const lost = retyped(planning.plan);
  if (lost.length > 0) {
    return `${retype}: ${lost.join(", ")}`;
  }
  if (planning.fixes.length > 0) {
    return "Fix what is marked first.";
  }
  const [stop] = planning.draft.findings?.errors ?? [];
  if (stop !== undefined) {
    return firstSentence(stop);
  }
  return short ? "Enter the state passphrase." : undefined;
}

const usedKeys = (keys: TargetKeyChanges, names: string[]): TargetKeyChanges | undefined => {
  const used = Object.entries(keys).filter(([name]) => names.includes(name));
  return used.length === 0 ? undefined : Object.fromEntries(used);
};

async function applyPlan(planning: Planning, passphrase: string): Promise<boolean> {
  const { effective } = planning.draft;
  return sendAgain(async () => {
    const newest = await api.setupStatus();
    const saved = newest.settings;
    if (saved === undefined || settlePlan(newest).length > 0) {
      return false;
    }
    const plan = readPlan();
    const { nodeAddresses, nodeAddresses6 } = plan.typed;
    const sent = switchedBackOn(
      {
        ...formOf(saved, newest.etcdRestoreLeftOff),
        ...plan.typed,
        ...(nodeAddresses === undefined ? {} : { nodeAddresses: effective.nodeAddresses }),
        ...(nodeAddresses6 === undefined ? {} : { nodeAddresses6: effective.nodeAddresses6 }),
      },
      saved,
    );
    writePlan((p) => ({ ...p, opened: p.opened ?? saved, sent, sentStamp: newest.settingsStamp }));
    await api.setup(sent, passphrase, {
      stamp: newest.settingsStamp,
      targetKeys: usedKeys(
        plan.keys,
        (sent.backupTargets ?? []).map((t) => t.name),
      ),
    });
    return true;
  });
}

function clashesOf({ status, plan }: Planning): ReadonlyMap<SettingKey, JSX.Element> {
  const saved = plan.opened ?? status.settings;
  if (saved === undefined) {
    return new Map();
  }
  return new Map(
    plan.theirs.map((key) => [
      key,
      <Theirs
        key={key}
        value={nowText(key, saved)}
        what={settingsWrites.apply}
        onUse={() => writePlan((p) => without(p, key))}
      />,
    ]),
  );
}

function Review({
  planning,
  reload,
  onClose,
  onStarted,
}: {
  planning: Planning;
  reload: () => Promise<void>;
  onClose: () => void;
  onStarted: () => void;
}): JSX.Element {
  const { status, changes, draft } = planning;
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const problem = reviewProblem(planning, ask && passphraseShort(passphrase));
  const apply = async (): Promise<void> => {
    if (problem !== undefined || changes.length === 0) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      if (await applyPlan(planning, passphrase)) {
        onStarted();
        return;
      }
      await reload();
    } catch (err) {
      setError(errorMessage(err));
    }
    setBusy(false);
  };
  return (
    <Dialog
      title="Review plan"
      onClose={onClose}
      onSubmit={() => {
        void apply();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit
            busy={busy}
            problem={problem}
            unchanged={changes.length === 0}
            told={draft.findings?.errors.some((e) => firstSentence(e) === problem) === true}
          >
            Apply
          </Submit>
        </>
      }
    >
      <div className="scroll">
        <table className="grid plan stack">
          <thead>
            <tr>
              <th scope="col">Setting</th>
              <th scope="col">Now</th>
              <th scope="col">After</th>
              <th scope="col">Page</th>
              <th scope="col">
                <span className="visually-hidden">Take out</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {changes.map(({ key, name, now, after }) => (
              <tr key={key}>
                <th scope="row">{name}</th>
                <td data-label="Now">{now}</td>
                <td data-label="After">
                  {after}
                  <Clashed of={key} />
                </td>
                <td data-label="Page">
                  <Link to={boxPath(key)} onClick={onClose}>
                    {pageName(settingHome[key])}
                  </Link>
                </td>
                <td className="row-action">
                  <button type="button" aria-label={`Remove ${name}`} onClick={() => writePlan((p) => without(p, key))}>
                    Remove
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <BusyClusters names={status.busyClusters} />
      <p>{settingsApplied}</p>
      {status.settingsUnapplied === true && <p>Also applies the settings saved earlier.</p>}
      <p className="muted">Takes 10 to 20 minutes.</p>
      <PreflightFindings findings={draft.findings} edit />
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

const noWarnings: string[] = [];

export function BoxFields({ box, planning }: { box: string; planning: Planning }): JSX.Element | null {
  const { draft, status } = planning;
  const { effective, form, set, shown } = draft;
  const [asking, setAsking] = useState(false);
  const saved = formOf(status.settings, status.etcdRestoreLeftOff);
  switch (box) {
    case "placement": {
      return <PlacementFields draft={draft} advancedOpen={false} />;
    }
    case "addresses": {
      return (
        <>
          <AddressFields draft={draft} />
          <LinkFields draft={draft} />
          <AdvancedFields
            bare
            open
            fixed={draft.fixed !== undefined}
            form={form}
            set={set}
            shown={shown}
            warnings={noWarnings}
            onOpen={setAsking}
          />
        </>
      );
    }
    case "available": {
      return (
        <>
          <WorkloadChoices
            values={effective}
            save={set}
            storages={draft.clusterStorages}
            bridges={draft.clusterBridges}
            problem={shown("workload")}
          />
          <VMIDRangeField values={effective} save={set} error={shown("vmIDRange")} />
        </>
      );
    }
    case "options": {
      return (
        <>
          <HAChoice values={effective} save={set} />
          <HARulesChoice values={effective} save={set} />
          <SysAuditChoice values={effective} save={set} />
          <BootLogsChoice values={effective} save={set} />
        </>
      );
    }
    case "naming": {
      return (
        <>
          <DnsFields draft={draft} />
          <NameFields draft={draft} />
          <TimeZoneField form={form} set={set} shown={shown} />
        </>
      );
    }
    case "proxy": {
      return <ProxyFields form={effective} set={set} shown={shown} saved={saved} />;
    }
    case "mirrors": {
      return <MirrorFields form={effective} set={set} shown={shown} />;
    }
    case "site-ca": {
      return (
        <SiteCAField
          form={effective}
          set={set}
          shown={shown}
          siteRoots={draft.findings?.missingRoots}
          places={status.siteCAPlaces}
        />
      );
    }
    case "headlamp": {
      return (
        <>
          <HeadlampChoice form={effective} set={set} />
          <HeadlampActionsChoice form={effective} set={set} />
        </>
      );
    }
    case "restores": {
      return (
        <>
          <EtcdRestoreChoice form={effective} set={set} onAsk={() => setAsking(true)} />
          <EtcdRestoreConfirm
            open={asking}
            onClose={() => setAsking(false)}
            onConfirm={() => {
              set("etcdRestore", true);
              setAsking(false);
            }}
          />
        </>
      );
    }
    case "refresh": {
      return <RefreshChoice form={effective} set={set} shown={shown} nodes={draft.nodes.map((n) => n.node)} />;
    }
    case "activity": {
      return <AuditLogChoice form={effective} set={set} />;
    }
    default: {
      return null;
    }
  }
}

export const boxKeys = (box: string): SettingKey[] => settingKeys.filter((k) => settingFacts[k].box === box);

export const boxChanged = ({ changes, fixes }: Planning, box: string): boolean =>
  [...changes.map((c) => c.key), ...fixes].some((k) => settingFacts[k].box === box);
