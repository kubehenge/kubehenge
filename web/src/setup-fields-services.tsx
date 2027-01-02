import type { JSX } from "react";

import { SetupUpgrades } from "./ApplianceUpgrades";
import { BackupTargets } from "./BackupTargets";
import { SameHostWarning } from "./ManagementHealth";
import { OIDCProviders } from "./OIDCProviders";
import type { SetupDraft } from "./setup-draft";
import type { FieldsProps } from "./setup-fields-common";
import { SetupAdvanced, SwitchRow } from "./SetupParts";
import { Dialog, Field, minPassphrase, Clashed } from "./ui";
import { WizardGroup } from "./WizardGroup";

export function HeadlampChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <>
      <SwitchRow
        checked={form.headlampSignIn}
        onChange={(on) => set("headlampSignIn", on)}
        label="Sign in as cluster-admin"
        hint="Anyone with a kubeconfig gets full rights in Headlamp."
      />
      <Clashed of="headlampSignIn" />
    </>
  );
}

export function HeadlampActionsChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <>
      <SwitchRow
        checked={form.headlampActions}
        onChange={(on) => set("headlampActions", on)}
        label="Helm and Prometheus charts"
        hint="Users manage Helm releases with their own cluster credentials."
      />
      <Clashed of="headlampActions" />
    </>
  );
}

export function EtcdRestoreChoice({
  form,
  set,
  onAsk,
}: Omit<FieldsProps, "shown"> & { onAsk: () => void }): JSX.Element {
  return (
    <>
      <SwitchRow
        checked={form.etcdRestore}
        disabled={form.restoreLeftOff}
        onChange={(on) => {
          if (on) {
            onAsk();
          } else {
            set("etcdRestore", false);
          }
        }}
        label="Restore through guest agent"
        hint={
          form.restoreLeftOff ? "Needs VM.GuestAgent.Unrestricted on /." : "Grants a root shell in every cluster VM."
        }
      />
      <Clashed of="etcdRestore" />
    </>
  );
}

export function EtcdRestoreConfirm({
  open,
  onClose,
  onConfirm,
}: {
  open: boolean;
  onClose: () => void;
  onConfirm: () => void;
}): JSX.Element | null {
  if (!open) {
    return null;
  }
  return (
    <Dialog
      title="Allow guest agent restores"
      onClose={onClose}
      onSubmit={onConfirm}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger">
            Allow
          </button>
        </>
      }
    >
      <p>
        Kubehenge gets VM.GuestAgent.Unrestricted on the clusters&apos; pool. Whoever holds that token has a root shell
        in every cluster VM.
      </p>
      <p className="hint">Takes effect when you apply the settings.</p>
    </Dialog>
  );
}

export function PassphraseFields({ form, set, shown }: FieldsProps): JSX.Element {
  return (
    <>
      <Field label="State passphrase" hint={`At least ${minPassphrase} characters.`} error={shown("passphrase")}>
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="current-password"
            value={form.passphrase}
            onChange={(e) => set("passphrase", e.target.value)}
          />
        )}
      </Field>
      <p className="muted">Lost, it cannot be recovered. Keep it in a password manager.</p>
    </>
  );
}

export function ServiceFields({ draft, onAskRestore }: { draft: SetupDraft; onAskRestore: () => void }): JSX.Element {
  const { form, set } = draft;
  const showAll = draft.attempted.has("Services");
  return (
    <>
      {!draft.manage && (
        <>
          <WizardGroup title="Backup targets" id="backup-targets">
            <BackupTargets initial={form.backupTargets} showAll={showAll} onChange={(v) => set("backupTargets", v)} />
            {draft.sameHost && form.backupTargets.length === 0 && <SameHostWarning />}
          </WizardGroup>
          <WizardGroup title="Automatic upgrades" id="automatic-upgrades">
            <SetupUpgrades />
          </WizardGroup>
          <WizardGroup title="Identity providers" id="identity-providers">
            <OIDCProviders initial={form.clusterOIDC} showAll={showAll} onChange={(v) => set("clusterOIDC", v)} />
          </WizardGroup>
        </>
      )}
      <SetupAdvanced title="Headlamp" note="Sign-in, actions" open={!form.headlampSignIn || !form.headlampActions}>
        <HeadlampChoice form={form} set={set} />
        <HeadlampActionsChoice form={form} set={set} />
      </SetupAdvanced>
      <SetupAdvanced title="Restore" note="Etcd restore" open={!form.etcdRestore}>
        <EtcdRestoreChoice form={form} set={set} onAsk={onAskRestore} />
      </SetupAdvanced>
    </>
  );
}
