import { useState, type JSX } from "react";

import { api } from "./api";
import { Reason, blockOf, GateButton } from "./blocked";
import { DiscardDialog, useDiscardPrompt } from "./Discard";
import { ApplyDialog } from "./Setup";
import type { ManagementAutomatic, ManagementUpgrade, SetupStatus } from "./types";
import {
  dateTime,
  ErrorBox,
  Field,
  errorMessage,
  minPassphrase,
  passphraseShort,
  useStatePassphrase,
  passphraseWhy,
} from "./ui";

const componentNames: Record<string, string> = {
  talos: "Talos",
  kubernetes: "Kubernetes",
  cluster_api: "Cluster API",
  capmox: "Proxmox VE provider",
  rke2: "RKE2 providers",
  k3s: "k3s providers",
  ipam_in_cluster: "IP address management",
  helm_addon: "Add-on Provider for Helm",
  talos_bootstrap: "Talos bootstrap provider",
  talos_control_plane: "Talos control-plane provider",
  cert_manager: "cert-manager",
  capi_operator: "Cluster API Operator",
  kubehenge: "Kubehenge",
};

export const componentName = (c: string): string => componentNames[c] ?? c;

function Changes({ upgrade: u }: { upgrade: ManagementUpgrade }): JSX.Element {
  const changes = u.changes ?? [];
  if (changes.length === 0) {
    return <p>No component changes version</p>;
  }
  return (
    <table className="grid">
      <thead>
        <tr>
          <th scope="col">Component</th>
          <th scope="col">Now</th>
          <th scope="col">After</th>
        </tr>
      </thead>
      <tbody>
        {changes.map((c) => (
          <tr key={c.component}>
            <td>{componentName(c.component)}</td>
            <td>{c.from ?? "Unknown"}</td>
            <td>{c.to ?? "Not installed"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export function ManagementBehind({
  status,
  onStarted,
}: {
  status: SetupStatus;
  onStarted: () => void;
}): JSX.Element | null {
  const [open, setOpen] = useState(false);
  const { upgrade: u, settings } = status;
  const block = blockOf(status.blocked, "managementUpgrade");
  if (u?.behind !== true || !settings || status.job?.state === "running") {
    return null;
  }
  const failed = status.job?.automatic === true && status.job.state === "failed";
  return (
    <>
      <output className="notice behind">
        <span>
          Running {u.applied}. {failed ? `The automatic upgrade to ${u.carried} failed.` : `${u.carried} is ready.`}
        </span>
        <GateButton type="button" className="primary" reason={block?.why} onClick={() => setOpen(true)}>
          Upgrade…
        </GateButton>
        <Reason block={block} />
      </output>
      {open && (
        <ApplyDialog
          title="Upgrade management cluster"
          action="Upgrade"
          settings={settings}
          busy={status.busyClusters}
          onClose={() => setOpen(false)}
          onStarted={() => {
            setOpen(false);
            onStarted();
          }}
        >
          <Changes upgrade={u} />
          <p className="muted">One node at a time. Clusters keep running.</p>
        </ApplyDialog>
      )}
    </>
  );
}

export function LeaveGuard({ held }: { held: boolean }): JSX.Element {
  const discard = useDiscardPrompt(held);
  return <DiscardDialog discard={discard} title="Discard changes" />;
}

export interface ManagementSwitch {
  on: boolean;
  switching: boolean;
  passphrase: string;
  setPassphrase: (passphrase: string) => void;
  choose: (on: boolean) => void;
  problem: string | undefined;
  busy: boolean;
  error: string | undefined;
  apply: (onChanged: () => Promise<void>) => Promise<void>;
}

export function useManagementSwitch(m: ManagementAutomatic | undefined): ManagementSwitch {
  const [wanted, setWanted] = useState<boolean>();
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const now = m?.on === true;
  const on = wanted ?? now;
  const switching = on !== now;
  return {
    on,
    switching,
    passphrase,
    setPassphrase,
    choose: (chosen) => {
      setWanted(chosen === now ? undefined : chosen);
      setError(undefined);
      if (!chosen) {
        setPassphrase("");
      }
    },
    problem:
      switching && on && ask && passphraseShort(passphrase) ? `Use at least ${minPassphrase} characters` : undefined,
    busy,
    error,
    apply: async (onChanged) => {
      setBusy(true);
      setError(undefined);
      try {
        await (on ? api.automaticManagement(passphrase) : api.stopAutomaticManagement());
        await onChanged();
        setWanted(undefined);
        setPassphrase("");
      } catch (err) {
        setError(errorMessage(err));
        await onChanged();
      } finally {
        setBusy(false);
      }
    },
  };
}

function StatePassphraseField({
  value,
  busy,
  onChange,
  onRenew,
}: {
  value: string;
  busy: boolean;
  onChange: (value: string) => void;
  onRenew: (() => void) | undefined;
}): JSX.Element {
  return (
    <>
      <Field label="State passphrase" hint={`At least ${minPassphrase} characters`}>
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="current-password"
            value={value}
            onChange={(e) => onChange(e.target.value)}
          />
        )}
      </Field>
      {onRenew !== undefined && (
        <GateButton disabled={busy} reason={passphraseWhy(value)} onClick={onRenew}>
          Switch on
        </GateButton>
      )}
    </>
  );
}

export function AutomaticManagement({
  management: m,
  hour,
  timeZone,
  draft,
  onChanged,
}: {
  management: ManagementAutomatic;
  hour: number;
  timeZone: string;
  draft: ManagementSwitch;
  onChanged: () => Promise<void>;
}): JSX.Element | null {
  const [asking, setAsking] = useState(false);
  const [renewing, setRenewing] = useState(false);
  const [error, setError] = useState<string>();
  const [left, setLeft] = useState<string>();
  const ask = useStatePassphrase();
  const { passphrase, setPassphrase } = draft;
  const busy = renewing || draft.busy;
  if (!m.possible && !m.on) {
    return null;
  }
  const renew = async (what: "switch" | "token"): Promise<void> => {
    setRenewing(true);
    setError(undefined);
    setLeft(undefined);
    try {
      if (what === "token") {
        const renewed = await api.replaceUpgradeToken();
        setLeft(renewed.left);
      } else {
        await api.automaticManagement(passphrase);
      }
      setAsking(false);
      setPassphrase("");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      await onChanged();
      setRenewing(false);
    }
  };
  const since = m.since === undefined ? "" : dateTime(m.since);
  const when = `${String(hour).padStart(2, "0")}:00 (${timeZone})`;
  return (
    <>
      <Field
        label="Management cluster"
        hint={m.on ? `On since ${since} by ${m.by ?? ""}, upgrading at ${when} as ${m.user}` : undefined}
      >
        {(id) => (
          <select
            id={id}
            value={draft.on ? "on" : "off"}
            disabled={busy}
            onChange={(e) => {
              setAsking(false);
              setLeft(undefined);
              draft.choose(e.target.value === "on");
            }}
          >
            <option value="off">By hand</option>
            <option value="on">After each Kubehenge upgrade</option>
          </select>
        )}
      </Field>
      <ManagementNotes management={m} left={left} />
      {(asking || (ask && draft.switching && draft.on)) && (
        <StatePassphraseField
          value={passphrase}
          onChange={setPassphrase}
          busy={busy}
          onRenew={
            asking
              ? () => {
                  void renew("switch");
                }
              : undefined
          }
        />
      )}
      <ErrorBox
        message={
          draft.error ??
          error ??
          m.failed ??
          (m.keyLost === true ? "Automatic upgrades are off. Their API token is gone." : undefined)
        }
      />
      {m.on && !asking && (
        <TokenButtons
          management={m}
          busy={busy}
          onRenew={() => {
            if (ask) {
              setAsking(true);
            } else {
              void renew("switch");
            }
          }}
          onReplace={() => {
            void renew("token");
          }}
        />
      )}
    </>
  );
}

function TokenButtons({
  management: m,
  busy,
  onRenew,
  onReplace,
}: {
  management: ManagementAutomatic;
  busy: boolean;
  onRenew: () => void;
  onReplace: () => void;
}): JSX.Element {
  if (m.keyLost === true || m.refused === true) {
    return (
      <button type="button" disabled={busy} onClick={onRenew}>
        Renew token
      </button>
    );
  }
  return <NewToken blocked={m.tokenBlocked} busy={busy} onClick={onReplace} />;
}

function ManagementNotes({
  management: m,
  left,
}: {
  management: ManagementAutomatic;
  left: string | undefined;
}): JSX.Element | null {
  if (!m.on) {
    return null;
  }
  return (
    <>
      {m.imageStorage !== undefined && <p className="muted">Also writes VM templates on {m.imageStorage}.</p>}
      {m.waiting !== undefined && <p className="muted">{m.waiting}</p>}
      {left !== undefined && <p className="muted">Old token {left} is left. Delete it in Proxmox VE.</p>}
    </>
  );
}

function NewToken({
  blocked,
  busy,
  onClick,
}: {
  blocked: string | undefined;
  busy: boolean;
  onClick: () => void;
}): JSX.Element {
  return (
    <>
      <GateButton disabled={busy} reason={blocked} onClick={onClick}>
        Renew token
      </GateButton>
      {blocked !== undefined && <p className="muted">{blocked}</p>}
    </>
  );
}
