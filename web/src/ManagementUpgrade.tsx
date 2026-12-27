import { useState, type JSX } from "react";

import { api } from "./api";
import { Reason, blockOf, GateButton } from "./blocked";
import { ApplyDialog } from "./Setup";
import type { ManagementAutomatic, ManagementUpgrade, SetupStatus } from "./types";
import { dateTime, ErrorBox, Field, errorMessage, minPassphrase, passphraseShort, useStatePassphrase } from "./ui";

// The module's names for the management cluster's components, in words.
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

// ManagementBehind says when the management cluster runs what an older release applied, and
// upgrades it with the settings it has, as Apply again does.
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
  // A failed automatic run is otherwise only seen on the Management cluster page, with its log.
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

// AutomaticManagement lets the management cluster follow Kubehenge's own upgrades. An apply switches
// it on, so the control is a plain switch. A state that requires a passphrase asks for it inline.
export function AutomaticManagement({
  management: m,
  hour,
  timeZone,
  onChanged,
}: {
  management: ManagementAutomatic;
  hour: number;
  timeZone: string;
  onChanged: () => Promise<void>;
}): JSX.Element | null {
  const [asking, setAsking] = useState(false);
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [left, setLeft] = useState<string>();
  const ask = useStatePassphrase();
  if (!m.possible && !m.on) {
    return null;
  }
  const change = async (on: boolean | "token"): Promise<void> => {
    setBusy(true);
    setError(undefined);
    setLeft(undefined);
    try {
      if (on === "token") {
        const renewed = await api.replaceUpgradeToken();
        setLeft(renewed.left);
      } else {
        await (on ? api.automaticManagement(passphrase) : api.stopAutomaticManagement());
      }
      setAsking(false);
      setPassphrase("");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      await onChanged();
      setBusy(false);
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
            value={m.on || asking ? "on" : "off"}
            disabled={busy}
            onChange={(e) => {
              if (e.target.value === "off") {
                setAsking(false);
                if (m.on) {
                  void change(false);
                }
              } else if (ask) {
                setAsking(true);
              } else {
                void change(true);
              }
            }}
          >
            <option value="off">By hand</option>
            <option value="on">After each Kubehenge upgrade</option>
          </select>
        )}
      </Field>
      <ManagementNotes management={m} left={left} />
      {asking && (
        <Field label="State passphrase" hint={`At least ${minPassphrase} characters`}>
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
      {asking && (
        <button
          type="button"
          disabled={busy || passphraseShort(passphrase)}
          onClick={() => {
            void change(true);
          }}
        >
          Switch on
        </button>
      )}
      <ErrorBox
        message={
          error ?? m.failed ?? (m.keyLost === true ? "Automatic upgrades are off. Their API token is gone." : undefined)
        }
      />
      {m.on && (m.keyLost === true || m.refused === true) && !asking && (
        <button
          type="button"
          disabled={busy}
          onClick={() => {
            if (ask) {
              setAsking(true);
            } else {
              void change(true);
            }
          }}
        >
          Renew token
        </button>
      )}
      {m.on && m.keyLost !== true && m.refused !== true && !asking && (
        <NewToken
          blocked={m.tokenBlocked}
          busy={busy}
          onClick={() => {
            void change("token");
          }}
        />
      )}
    </>
  );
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
      <button type="button" disabled={busy || blocked !== undefined} onClick={onClick}>
        Renew token
      </button>
      {blocked !== undefined && <p className="muted">{blocked}</p>}
    </>
  );
}
