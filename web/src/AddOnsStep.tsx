import type { JSX, ReactNode } from "react";

import { AlertingFields } from "./Alerting";
import {
  BackupFieldset,
  BackupSourcesField,
  backupCredentialHint,
  backupKeys,
  backupsHint,
  classTargets,
  targetPlace,
  noTargets,
  type OfferedTarget,
} from "./Backups";
import { CertificatesFields } from "./Certificates";
import { MeshPeersField, meshInfo } from "./ClusterMesh";
import { ModeSelect, describe } from "./ClusterUpgrades";
import {
  addonCPU,
  addonCostMiB,
  gibText,
  addonMemory,
  newUpgrades,
  type Form,
  type AddonKey,
  addonRoomProblem,
  addonsProblem,
  backupsChosen,
  backupsWait,
  keyWaitText,
  type FieldKey,
  coresText,
  etcdOffered,
  hasManagementProxy,
  hasManagementProxyCA,
  keyRequired,
  hasTargetKey,
  takesTargetKey,
  logsChosen,
  machineLeast,
  offersMesh,
  rancherMinimumCores,
  snapshotsWait,
  snapshotsWaitText,
  variable,
} from "./create-form";
import { targetKeyLink } from "./CreateCheck";
import type { StepProps } from "./CreateSteps";
import type { CredentialKey } from "./CredentialField";
import { EgressFields, egressFields } from "./EgressProxy";
import { EtcdSnapshotFieldset, etcdSnapshotsInfo, toTarget } from "./EtcdSnapshots";
import { GitOpsFields, gitOpsFields, gitOpsTrustHint } from "./GitOps";
import { LogsFields, logsHint, logsNeedMonitoring } from "./Logs";
import { NamespaceLabelsField } from "./NamespaceLabels";
import { maxDNSNameLength } from "./network";
import { PodSecurityFields, cisInfo } from "./PodSecurity";
import type { ClusterClass } from "./types";
import {
  Field,
  Info,
  Status,
  filled,
  headlampHint,
  headlampViewHint,
  headlampViewLabel,
  istioHint,
  registerHint,
} from "./ui";
import { AdvancedGroup } from "./WizardGroup.tsx";

// HeadlampAddOn installs Headlamp, at a host name of its own if one is given, and read-only for
// everyone if asked.
function HeadlampAddOn({ form, set, shown }: Pick<StepProps, "form" | "set" | "shown">): JSX.Element {
  return (
    <>
      <label className="check">
        <input type="checkbox" checked={form.headlamp} onChange={(e) => set("headlamp", e.target.checked)} /> Install
        Headlamp
      </label>
      <Info about="Headlamp">{headlampHint}</Info>
      {form.headlamp && (
        <fieldset className="group" aria-label="Headlamp settings">
          <Field label="Host name" error={shown("headlampHostname")}>
            {(id) => (
              <input
                id={id}
                value={form.headlampHostname}
                maxLength={maxDNSNameLength}
                onChange={(e) => set("headlampHostname", e.target.value.trim())}
              />
            )}
          </Field>
          <label className="check">
            <input
              type="checkbox"
              checked={form.headlampView}
              aria-describedby="headlamp-view-hint"
              onChange={(e) => set("headlampView", e.target.checked)}
            />{" "}
            {headlampViewLabel}
          </label>
          <p className="hint" id="headlamp-view-hint">
            {headlampViewHint}
          </p>
        </fieldset>
      )}
    </>
  );
}

// LogsAddOn keeps logs, offered only beside monitoring, whose Grafana reads them.
function LogsAddOn({
  form,
  set,
  showAll,
}: Pick<StepProps, "form" | "set"> & { showAll: boolean | undefined }): JSX.Element {
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          checked={logsChosen(form)}
          disabled={!form.monitoring}
          aria-describedby={form.monitoring ? undefined : "logs-hint"}
          onChange={(e) => set("logs", { ...form.logs, enabled: e.target.checked })}
        />{" "}
        Keep logs
      </label>
      <Info about="logs">{logsHint}</Info>
      {!form.monitoring && (
        <p className="hint" id="logs-hint">
          {logsNeedMonitoring}
        </p>
      )}
      {logsChosen(form) && (
        <fieldset className="group">
          <legend>Logs</legend>
          <LogsFields value={form.logs} onChange={(l) => set("logs", l)} showAll={showAll} />
        </fieldset>
      )}
    </>
  );
}

// BackupsChoice switches a new cluster's backups on, with their settings and the access key it
// gets. A key of its own is stored once the cluster exists, which needs Sys.Modify on the pool.
function BackupsChoice({
  form,
  set,
  shown,
  cls,
  canTrust,
  namespace,
}: StepProps & {
  cls: ClusterClass | undefined;
  canTrust: boolean | undefined;
  namespace: string | undefined;
}): JSX.Element {
  const targets = classTargets(cls);
  const none = targets.length === 0;
  const on = form.backups && !none;
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          checked={on}
          disabled={none}
          aria-describedby={none ? "backups-hint" : undefined}
          onChange={(e) => set("backups", e.target.checked)}
        />{" "}
        Back up with Velero
      </label>
      <Info about="backups">{backupsHint}</Info>
      {on && backupsWait(form, cls) && <Status state="warning" text={keyWaitText} />}
      {none && (
        <p className="hint" id="backups-hint">
          {noTargets}
        </p>
      )}
      {on && (
        <>
          <AccessKey
            form={form}
            set={set}
            shown={shown}
            canTrust={canTrust}
            namespace={namespace}
            target={targets.find((t) => t.name === form.backupFields.target)}
            waitText={backupsWait(form, cls) ? keyWaitText : undefined}
          />
          <details className="advanced" open={backupFieldKeys.some((k) => shown(k) !== undefined) ? true : undefined}>
            <summary>Schedule and retention</summary>
            <BackupFieldset
              value={form.backupFields}
              onChange={(f) => set("backupFields", f)}
              targets={targets}
              problems={{
                target: shown("backupTarget"),
                schedule: shown("backupSchedule"),
                timeZone: shown("backupTimeZone"),
                retention: shown("backupRetention"),
              }}
            />
            {namespace !== undefined && filled(form.backupFields.target) && (
              <BackupSourcesField
                namespace={namespace}
                self={form.name}
                target={form.backupFields.target}
                value={form.backupFields.readFrom}
                creating
                onChange={(readFrom) => set("backupFields", { ...form.backupFields, readFrom })}
              />
            )}
          </details>
        </>
      )}
    </>
  );
}

const backupFieldKeys: FieldKey[] = ["backupTarget", "backupSchedule", "backupTimeZone", "backupRetention"];
const etcdFieldKeys: FieldKey[] = ["etcdTarget", "etcdSchedule", "etcdKeep"];

// keyHint is the access key's hint: where an own key is optional, what leaving it empty does, and
// otherwise the folder to limit it to.
function keyHint(optional: boolean, waitText: string | undefined, folder: string): string {
  if (!optional) {
    return folder;
  }
  return waitText === undefined ? "Empty uses the target's key" : "Enter one to take snapshots at once";
}

// AccessKey takes the S3 access key that backups and etcd snapshots are both written with. It is
// stored once the cluster exists, which needs Sys.Modify on the pool.
function AccessKey({
  form,
  set,
  shown,
  canTrust,
  namespace,
  target,
  optional = false,
  waitText,
}: StepProps & {
  canTrust: boolean | undefined;
  namespace: string | undefined;
  /** The target the key is for, whose prefix the folder sits beneath. */
  target: OfferedTarget | undefined;
  /** The cluster does without a key of its own, taking the target's. */
  optional?: boolean;
  /** What happens to snapshots while no key exists at all. Unset where one does. */
  waitText?: string | undefined;
}): JSX.Element {
  const takes = takesTargetKey(form);
  const own = !takes && form.storeBackupKey && canTrust !== false;
  return (
    <fieldset className="group">
      <legend>{target === undefined ? "Access key" : `Access key for ${targetPlace(target)}`}</legend>
      {form.mayUseTargetKey &&
        [true, false].map((target) => (
          <label className="check" key={String(target)}>
            <input type="radio" checked={takes === target} onChange={() => set("useTargetKey", target)} />{" "}
            {target ? "Target's key" : "Own key"}
          </label>
        ))}
      {/* One line: what happens while no key exists, else where the key is limited to. */}
      {!takes && canTrust === false && <p className="hint">Storing it needs Sys.Modify on the workload pool</p>}
      {!takes && canTrust !== false && (
        <p className="hint">
          {keyHint(optional, waitText, optional ? "" : backupCredentialHint(namespace, form.name, target))}
        </p>
      )}
      {takes && target !== undefined && !hasTargetKey(form, target.name) && (
        <p className="hint">{targetKeyLink("Set a target key")}</p>
      )}
      {own &&
        backupKeys.map((k, i) => (
          <Field key={k.key} label={k.label} error={i === backupKeys.length - 1 ? shown("backupKey") : undefined}>
            {(id) => (
              <input
                id={id}
                type={k.plain === true ? "text" : "password"}
                autoComplete={k.plain === true ? "off" : "new-password"}
                spellCheck={false}
                data-first-key={i === 0 ? "" : undefined}
                value={form.backupKey[k.key] ?? ""}
                onChange={(e) => set("backupKey", { ...form.backupKey, [k.key]: e.target.value })}
              />
            )}
          </Field>
        ))}
    </fieldset>
  );
}

// EtcdSnapshotsChoice switches a new cluster's etcd snapshots on, as they are its way back from lost
// state. It takes the access key only when backups, which ask for it in their own block, are off.
function EtcdSnapshotsChoice({
  form,
  set,
  shown,
  cls,
  canTrust,
  namespace,
}: StepProps & {
  cls: ClusterClass | undefined;
  canTrust: boolean | undefined;
  namespace: string | undefined;
}): JSX.Element {
  return (
    <>
      <label className="check">
        <input type="checkbox" checked={form.etcdSnapshots} onChange={(e) => set("etcdSnapshots", e.target.checked)} />{" "}
        Take etcd snapshots
      </label>
      <Info about="etcd snapshots">{etcdSnapshotsInfo}</Info>
      {form.etcdSnapshots &&
        snapshotsWait(form, cls) &&
        (backupsWait(form, cls) ? (
          <p className="hint">Uses the key above</p>
        ) : (
          <Status state="warning" text={keyWaitText} />
        ))}
      {form.etcdSnapshots && (
        <>
          {!backupsChosen(form, cls) && toTarget(form.etcdFields.target) && (
            <AccessKey
              form={form}
              set={set}
              shown={shown}
              canTrust={canTrust}
              namespace={namespace}
              target={classTargets(cls).find((t) => t.name === form.etcdFields.target)}
              optional={!keyRequired(form, cls)}
              waitText={snapshotsWait(form, cls) ? snapshotsWaitText() : undefined}
            />
          )}
          <details className="advanced" open={etcdFieldKeys.some((k) => shown(k) !== undefined) ? true : undefined}>
            <summary>Schedule and retention</summary>
            <EtcdSnapshotFieldset
              value={form.etcdFields}
              onChange={(f) => set("etcdFields", f)}
              targets={classTargets(cls)}
              problems={{ target: shown("etcdTarget"), schedule: shown("etcdSchedule"), keep: shown("etcdKeep") }}
              distribution={cls?.distribution ?? ""}
            />
          </details>
        </>
      )}
    </>
  );
}

// A credential of the new cluster's reaches as far into what it runs as its admin kubeconfig,
// which Sys.Modify on its pool grants.
const tokenRefusal = "Needs Sys.Modify on the workload pool";

// CertificatesAddOn sets the certificates up, with the DNS provider's credential typed in here for
// the new cluster.
function CertificatesAddOn({
  form,
  set,
  canTrust,
  showAll = false,
}: Pick<StepProps, "form" | "set"> & {
  canTrust: boolean | undefined;
  showAll: boolean | undefined;
}): JSX.Element {
  return (
    <fieldset className="group">
      <legend className="visually-hidden">Certificates</legend>
      <CertificatesFields
        value={form.certificates}
        onChange={(f) => set("certificates", f)}
        showAll={showAll}
        mayShare={canTrust !== false}
        shareRefusal="You don't hold it"
        renderCredential={(label, hint) => (
          <Field
            label={label}
            hint={canTrust === false ? tokenRefusal : hint}
            info={canTrust === false ? undefined : "Add it later in Options. The cluster waits for it."}
          >
            {(id) => (
              <input
                id={id}
                type="password"
                autoComplete="new-password"
                spellCheck={false}
                disabled={canTrust === false}
                value={form.dns01Token}
                onChange={(e) => set("dns01Token", e.target.value)}
              />
            )}
          </Field>
        )}
        renderBinding={(label, hint) => (
          <Field
            label={label}
            hint={canTrust === false ? tokenRefusal : hint}
            info={canTrust === false ? undefined : "Add it later in Options. The cluster waits for it."}
          >
            {(id) => (
              <input
                id={id}
                type="password"
                autoComplete="new-password"
                spellCheck={false}
                disabled={canTrust === false}
                value={form.eabKey}
                onChange={(e) => set("eabKey", e.target.value)}
              />
            )}
          </Field>
        )}
      />
    </fieldset>
  );
}

// GitOpsChoices are the wizard's GitOps settings. The credentials they name are stored once the
// cluster exists, in its options.
function GitOpsChoices({ form, set, shown, canTrust }: StepProps & { canTrust: boolean | undefined }): JSX.Element {
  return (
    <>
      <GitOpsFields
        value={form.gitops}
        onChange={(g) => set("gitops", g)}
        problems={Object.fromEntries(gitOpsFields.map((f) => [f, shown(`gitops.${f}`)]))}
        locked={canTrust === false && form.gitops.engine === ""}
      />
      {canTrust === false && <p className="hint">{gitOpsTrustHint}</p>}
      {form.gitops.engine !== "" && form.gitops.clientSecret === "stored" && (
        <p className="hint">
          {form.gitops.engine === "flux"
            ? "Set the secret in Options to turn on Flux's interface"
            : "Argo CD uses PKCE until the secret is in Options"}
        </p>
      )}
    </>
  );
}

function RancherAddOn({ form, set, shown, canTrust }: StepProps & { canTrust: boolean | undefined }): JSX.Element {
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          checked={form.rancherInstall}
          disabled={canTrust === false && !form.rancherInstall}
          aria-describedby={canTrust === false ? "rancher-hint" : undefined}
          onChange={(e) => set("rancherInstall", e.target.checked)}
        />{" "}
        Install Rancher
      </label>
      <Info about="Rancher">
        Other clusters register with it, and it holds their admin credentials. Needs {rancherMinimumCores} cores per
        node.
      </Info>
      {canTrust === false && (
        <p className="hint" id="rancher-hint">
          Needs Sys.Modify on the workload pool
        </p>
      )}
      {form.rancherInstall ? (
        <Field label="Rancher host name" hint="Must resolve to the API address" error={shown("rancherHostname")}>
          {(id) => (
            <input
              id={id}
              value={form.rancherHostname}
              maxLength={maxDNSNameLength}
              onChange={(e) => set("rancherHostname", e.target.value.trim())}
            />
          )}
        </Field>
      ) : (
        // Shown where no Rancher is seen too: the user may not see the cluster that runs it.
        <div>
          <label className="check">
            <input
              type="checkbox"
              checked={form.rancherRegister}
              onChange={(e) => set("rancherRegister", e.target.checked)}
            />{" "}
            Register with Rancher
          </label>
          <Info about="registering with Rancher">{registerHint}</Info>
        </div>
      )}
    </>
  );
}

/**
 * AddonRoom says what keeps the add-ons chosen from running, or else how much memory and CPU they
 * take from the machines that carry them.
 */
export function AddonRoom({
  form,
  cls,
}: {
  form: StepProps["form"];
  cls: ClusterClass | undefined;
}): JSX.Element | null {
  const stranded = addonsProblem(form, cls) ?? addonRoomProblem(form, cls);
  if (stranded !== undefined) {
    return (
      <p className="field-error" role="alert">
        {stranded}
      </p>
    );
  }
  const used = addonMemory(form, cls);
  const requested = addonCPU(form, cls);
  if (used.mib === 0 && requested.millicores === 0) {
    return null;
  }
  const least = machineLeast(form, cls, form.workerReplicas > 0 ? "workerMachine" : "controlPlaneMachine");
  const node = form.workerReplicas > 0 ? "worker" : "control plane";
  const cores = form.rancherInstall ? Math.max(least.cores, rancherMinimumCores) : least.cores;
  const amounts = [
    ...(used.mib > 0 ? [`${gibText(used.mib)} of memory`] : []),
    ...(requested.millicores > 0 ? [`${requested.millicores} millicores of CPU`] : []),
  ];
  const names = [...new Set([...used.names, ...requested.names])];
  return (
    <p className="hint" id="addon-room">
      {`Add-ons use ${gibText(used.mib)} of memory in all`}
      <Info about="add-on resources">{`Each ${node} needs at least ${gibText(least.memoryMiB)} and ${coresText(cores)}. Add-ons use about ${amounts.join(" and ")}: ${names.join(", ")}.`}</Info>
    </p>
  );
}

// PendingSecret takes the values of a credential for the new cluster, stored once it exists.
function PendingSecret({
  form,
  set,
  purpose,
  label,
  keys,
  canTrust,
}: Pick<StepProps, "form" | "set"> & {
  purpose: string;
  label: string;
  keys: CredentialKey[];
  canTrust: boolean | undefined;
}): JSX.Element {
  const values = form.alertingSecrets[purpose] ?? {};
  return (
    <fieldset className="group">
      <legend>{label}</legend>
      {canTrust === false && <p className="hint">{tokenRefusal}</p>}
      {keys.map((k) => (
        <Field key={k.key} label={k.label}>
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="new-password"
              spellCheck={false}
              disabled={canTrust === false}
              value={values[k.key] ?? ""}
              onChange={(e) =>
                set("alertingSecrets", {
                  ...form.alertingSecrets,
                  [purpose]: { ...values, [k.key]: e.target.value },
                })
              }
            />
          )}
        </Field>
      ))}
    </fieldset>
  );
}

function MonitoringAddOn({
  form,
  set,
  shown,
  canTrust,
}: Pick<StepProps, "form" | "set" | "shown"> & { canTrust: boolean | undefined }): JSX.Element {
  return (
    <>
      <label className="check">
        <input type="checkbox" checked={form.monitoring} onChange={(e) => set("monitoring", e.target.checked)} />{" "}
        Install monitoring
      </label>
      <Info about="monitoring">
        Prometheus, Alertmanager and Grafana. Grafana&apos;s admin password is in Secret
        monitoring/kube-prometheus-stack-grafana.
      </Info>
      {form.monitoring && (
        <>
          <Field label="Grafana host name" error={shown("grafanaHostname")}>
            {(id) => (
              <input
                id={id}
                value={form.grafanaHostname}
                maxLength={maxDNSNameLength}
                onChange={(e) => set("grafanaHostname", e.target.value.trim())}
              />
            )}
          </Field>
          <AlertingFields
            value={form.alerting}
            onChange={(a) => set("alerting", a)}
            renderCredential={(purpose, label, keys) => (
              <PendingSecret form={form} set={set} purpose={purpose} label={label} keys={keys} canTrust={canTrust} />
            )}
          />
        </>
      )}
    </>
  );
}

function MeshAddOn({
  form,
  set,
  namespace,
}: Pick<StepProps, "form" | "set"> & { namespace: string | undefined }): JSX.Element {
  return (
    <>
      <label className="check">
        <input type="checkbox" checked={form.clusterMesh} onChange={(e) => set("clusterMesh", e.target.checked)} /> Join
        a Cluster Mesh
      </label>
      <Info about="Cluster Mesh">{meshInfo}</Info>
      {form.clusterMesh && namespace !== undefined && (
        <MeshPeersField
          namespace={namespace}
          self={form.name}
          value={form.meshPeers}
          onChange={(p) => set("meshPeers", p)}
        />
      )}
    </>
  );
}

// memoryText is an amount of memory as it is read at a glance, in GiB.
const memoryText = gibText;

// AddonCard is one add-on of the wizard: its switch, the memory its pods take, and its settings once chosen.
// A card that opens on its settings rather than a box to tick keeps its cost on a line of its own.
function AddonCard({
  mib,
  on,
  children,
  corner = false,
  neededBy,
}: {
  mib: number;
  on: boolean;
  children: ReactNode;
  corner?: boolean;
  /** What installs it although the card is off, so that its memory counts. */
  neededBy?: string | undefined;
}): JSX.Element {
  const chosen = on || neededBy !== undefined;
  return (
    <div className={["addon-card", chosen && "chosen", corner && "corner"].filter(Boolean).join(" ")}>
      {mib > 0 && <span className="addon-cost">{`+${memoryText(mib)} memory`}</span>}
      {children}
      {!on && neededBy !== undefined && <p className="hint">{`Needed by ${neededBy}`}</p>}
    </div>
  );
}

type AddOnsProps = StepProps & {
  cls: ClusterClass | undefined;
  canTrust: boolean | undefined;
  namespace: string | undefined;
  showAll?: boolean;
};

// The add-ons that install cert-manager along, as addonTotal counts it.
function certManagerNeededBy(form: Form): string | undefined {
  if (form.monitoring) {
    return "monitoring";
  }
  return form.rancherInstall ? "Rancher" : undefined;
}

// AddonCards are the add-ons a class offers, each a card with what it costs in memory.
function AddonCards({
  step: { form, set, shown, cls, canTrust, namespace, showAll },
}: {
  step: AddOnsProps;
}): JSX.Element {
  const cost = (key: AddonKey): number => addonCostMiB(cls, [key]);
  return (
    <div className="addon-cards">
      <AddonCard mib={cost("headlamp")} on={form.headlamp}>
        <HeadlampAddOn form={form} set={set} shown={shown} />
      </AddonCard>
      <AddonCard mib={cost("monitoring")} on={form.monitoring}>
        <MonitoringAddOn form={form} set={set} shown={shown} canTrust={canTrust} />
      </AddonCard>
      {variable(cls, "logs") && (
        <AddonCard mib={cost("logs")} on={logsChosen(form)}>
          <LogsAddOn form={form} set={set} showAll={showAll} />
        </AddonCard>
      )}
      <AddonCard
        mib={cost(form.rancherInstall ? "rancher" : "rancherAgent")}
        on={form.rancherInstall || form.rancherRegister}
      >
        <RancherAddOn form={form} set={set} shown={shown} canTrust={canTrust} />
      </AddonCard>
      {variable(cls, "backups") && (
        <AddonCard mib={cost("backups")} on={form.backups}>
          <BackupsChoice form={form} set={set} shown={shown} cls={cls} canTrust={canTrust} namespace={namespace} />
        </AddonCard>
      )}
      {etcdOffered(cls) && (
        <AddonCard mib={0} on={form.etcdSnapshots}>
          <EtcdSnapshotsChoice
            form={form}
            set={set}
            shown={shown}
            cls={cls}
            canTrust={canTrust}
            namespace={namespace}
          />
        </AddonCard>
      )}
      {variable(cls, "certificates") && (
        <AddonCard mib={cost("certManager")} on={form.certificates.enabled} neededBy={certManagerNeededBy(form)}>
          <CertificatesAddOn form={form} set={set} canTrust={canTrust} showAll={showAll} />
        </AddonCard>
      )}
      {variable(cls, "gitops") && (
        <AddonCard mib={cost(form.gitops.engine === "flux" ? "flux" : "argocd")} on={form.gitops.engine !== ""} corner>
          <GitOpsChoices form={form} set={set} shown={shown} canTrust={canTrust} />
        </AddonCard>
      )}
    </div>
  );
}

function windowHint(form: Form): string {
  return Object.keys(form.upgradeWindow ?? {}).length === 0
    ? `Upgrades run daily 02:00 to 06:00, ${form.siteZone} time`
    : describe(newUpgrades(form), form.nodeImages);
}

// AdvancedAddons are the add-ons few clusters want.
function AdvancedAddons({ step: { form, set, cls, namespace } }: { step: AddOnsProps }): JSX.Element | null {
  const cost = (key: AddonKey): number => addonCostMiB(cls, [key]);
  const istio = variable(cls, "istio") !== undefined;
  const mesh = offersMesh(form, cls);
  if (!istio && !mesh) {
    return null;
  }
  return (
    <AdvancedGroup>
      <div className="addon-cards">
        {variable(cls, "istio") && (
          <AddonCard mib={cost("istio")} on={form.istio}>
            <label className="check">
              <input type="checkbox" checked={form.istio} onChange={(e) => set("istio", e.target.checked)} /> Install
              Istio
            </label>
            <Info about="Istio">{istioHint}</Info>
          </AddonCard>
        )}
        {offersMesh(form, cls) && (
          <AddonCard mib={cost("clusterMesh")} on={form.clusterMesh}>
            <MeshAddOn form={form} set={set} namespace={namespace} />
          </AddonCard>
        )}
      </div>
    </AdvancedGroup>
  );
}

export function AddOnsStep(step: AddOnsProps): JSX.Element {
  return (
    <>
      <AddonCards step={step} />
      <AdvancedAddons step={step} />
      <AddonRoom form={step.form} cls={step.cls} />
    </>
  );
}

/** PoliciesStep holds what every node and workload of the cluster is held to: the proxy, hardening, pod security and upgrades. */
export function PoliciesStep(props: AddOnsProps & { advanced?: ReactNode }): JSX.Element {
  const { form, set, cls, shown, advanced } = props;
  return (
    <>
      {variable(cls, "egressProxy") && (
        <EgressFields
          value={form.egress}
          managementProxy={hasManagementProxy(cls)}
          managementProxyCA={hasManagementProxyCA(cls)}
          onChange={(e) => set("egress", e)}
          problems={Object.fromEntries(egressFields.map((f) => [f, shown(`egress.${f}`)]))}
        />
      )}
      {variable(cls, "cis") && (
        <>
          <label className="check">
            <input type="checkbox" checked={form.cis} onChange={(e) => set("cis", e.target.checked)} /> CIS hardening
          </label>
          <Info about="CIS hardening">{cisInfo}</Info>
        </>
      )}
      {variable(cls, "upgrades") && (
        <>
          <Field label="Upgrade automatically">
            {(id) => <ModeSelect id={id} value={form.upgradeMode} onChange={(m) => set("upgradeMode", m)} />}
          </Field>
          <label className="check">
            <input type="checkbox" checked={form.nodeImages} onChange={(e) => set("nodeImages", e.target.checked)} />{" "}
            {cls?.distribution === "talos" ? "Apply Talos patch releases" : "Update node images"}
          </label>
          <Info about={cls?.distribution === "talos" ? "Talos patch releases" : "node images"}>
            {cls?.distribution === "talos"
              ? "Upgrades the nodes in place, one at a time."
              : "Replaces the nodes with each new template build."}
          </Info>
          {(form.upgradeMode !== "off" || form.nodeImages) && <p className="hint">{windowHint(form)}</p>}
        </>
      )}
      <AdvancedGroup problem={shown("namespaceLabels") !== undefined}>
        <fieldset className="plain" aria-label="Pod security">
          {variable(cls, "podSecurity") && (
            <PodSecurityFields
              value={form.podSecurity}
              onChange={(p) => set("podSecurity", p)}
              cis={form.cis && variable(cls, "cis") !== undefined}
            />
          )}
          {variable(cls, "namespaceLabels") && (
            <NamespaceLabelsField
              value={form.namespaceLabels}
              onChange={(v) => set("namespaceLabels", v)}
              error={shown("namespaceLabels")}
            />
          )}
        </fieldset>
        {advanced}
      </AdvancedGroup>
    </>
  );
}
