import { useEffect, useState, type JSX } from "react";

import { api } from "./api";
import { WorkerFields } from "./Autoscaling";
import { GateButton } from "./blocked";
import {
  chosenNodeOS,
  controlPlaneSizes,
  formLoadBalancerValue,
  formReleaseMirror,
  firewallFieldsOf,
  addonRaise,
  machineLeast,
  createRoom,
  memoryNodeWarning,
  mostWorkers,
  nodeNamePrefixVariable,
  storageClassesVariable,
  setLoadBalancer,
  volumeWorkersWarning,
  templateMissing,
  variable,
  versionExamples,
  versionLabel,
  maxClusterName,
  maxNamespaceName,
  newNamespaceChoice,
  snapshotsProblems,
  ticksOf,
  withTicks,
  type FieldKey,
  type Form,
} from "./create-form";
import { SnapshotsField } from "./CsiPlugin";
import { maxEtcdQuotaGiB, minEtcdQuotaGiB } from "./EtcdSize";
import { FamiliesField } from "./Families";
import { FirewallField, type DatacenterFirewallState } from "./Firewall";
import { HostOutageField, graceVariable } from "./HostOutage";
import { LoadBalancerFields, passwordInfo, passwordLabel } from "./LoadBalancer";
import { MachineFields } from "./MachineFields";
import {
  addressIn,
  bitsOf,
  bridgeLabel,
  familiesOf,
  familyFieldLabel,
  familyNames,
  gatewayNetwork,
  maxMTU,
  maxQueues,
  maxVLAN,
  type Family,
  type FamilyChoice,
} from "./network";
import { baseTitle, choosable, cpuNote, findNodeOS, fipsCNI, macName, nodeOSKey, nodeOSLabel } from "./node-os";
import { NodeCustomisationFields } from "./NodeCustomisation";
import { NodeSettingsFields } from "./NodeSettings";
import { MirrorFields, ReleaseMirrorFields, TrustedCAField } from "./NodeSite";
import { NodeTimeoutFields } from "./NodeTimeouts";
import { OIDCProviders } from "./OIDCProviders";
import { HAField, HAGroupsField, PlacementFields, type HARulesRead } from "./Placement";
import { ServiceTicks } from "./ServiceTicks";
import { clusterKey } from "./start-from";
import { StorageClassesField } from "./StorageClasses";
import {
  TalosReleaseSelect,
  forRelease,
  missingReleases,
  talosExample,
  talosRelease,
  talosReleaseHint,
  useTalosReleases,
} from "./Talos";
import type {
  Bridge,
  Cluster,
  ClusterClass,
  FreeAddresses,
  NodeOSChoice,
  PveNode,
  Schema,
  Storage,
  TalosReleases,
  TemplateBuildRequest,
  TemplateBuilds,
  Versions,
} from "./types";
import {
  ErrorBox,
  Field,
  type FieldAria,
  bytes,
  cniName,
  distributionName,
  errorMessage,
  filled,
  sentence,
  shownNumber,
  typedNumber,
} from "./ui";
import { VMIDRangeStep } from "./VmidRange";
import { AdvancedGroup, WizardGroup } from "./WizardGroup.tsx";

const kubeadmVersion = /^v1\.\d+\.\d+$/u;

type TemplateKind = "kubeadm" | "talos" | "distribution";

const templateKind = (distribution: string): TemplateKind =>
  distribution === "kubeadm" || distribution === "talos" ? distribution : "distribution";

interface VersionToBuild {
  label: string;
  pattern: RegExp;
  example: string;
  missing: string[];
  preferred?: string;
}

interface Asking {
  kind: TemplateKind;
  distribution: string;
  field?: VersionToBuild;
}

interface ChosenNodeOS {
  os: NodeOSChoice | undefined;
  missing: string | undefined;
}

function templateBuildRequest(
  { kind, distribution }: Asking,
  version: string,
  os: NodeOSChoice | undefined,
): TemplateBuildRequest {
  if (kind === "talos") {
    return { distribution, talosVersion: version };
  }
  return {
    distribution,
    ...(kind === "kubeadm" && { kubernetesVersion: version }),
    ...(os !== undefined && { nodeOS: nodeOSKey(os) }),
  };
}

const requestKey = (req: TemplateBuildRequest): string =>
  [req.distribution, req.kubernetesVersion ?? req.talosVersion ?? "", req.nodeOS ?? ""].filter(Boolean).join("-");

function askFor(
  cls: ClusterClass | undefined,
  talos: TalosReleases | undefined,
  { os, missing: missingTemplate }: ChosenNodeOS,
): Asking | undefined {
  if (cls === undefined) {
    return undefined;
  }
  const { distribution } = cls;
  const kind = templateKind(distribution);
  if (kind !== "talos" && os !== undefined && !choosable(os)) {
    return undefined;
  }
  if (kind === "distribution") {
    return filled(missingTemplate) ? { kind, distribution } : undefined;
  }
  if (kind === "kubeadm") {
    const field = { label: "Kubernetes version to build", pattern: kubeadmVersion, example: "v1.36.5", missing: [] };
    return { kind, distribution, field };
  }
  const missing = talos ? missingReleases(talos) : [];
  if (!talos || (missing.length === 0 && !filled(talos.error))) {
    return undefined;
  }
  const field = {
    label: "Talos release to build",
    pattern: talosRelease,
    example: talosExample,
    missing,
    preferred: talos.default,
  };
  return { kind, distribution, field };
}

function VersionField({
  field,
  version,
  chosen,
  onChange,
}: {
  field: VersionToBuild;
  version: string;
  chosen: string;
  onChange: (v: string) => void;
}): JSX.Element {
  if (field.missing.length > 0) {
    return (
      <Field label={field.label}>
        {(id) => (
          <select id={id} value={chosen} onChange={(e) => onChange(e.target.value)}>
            {field.missing.map((v) => (
              <option key={v} value={v}>
                {v === field.preferred ? `${v} (default)` : v}
              </option>
            ))}
          </select>
        )}
      </Field>
    );
  }
  return (
    <Field
      label={field.label}
      hint={`Like ${field.example}`}
      error={version !== "" && !field.pattern.test(version) ? `Enter a version like ${field.example}` : undefined}
    >
      {(id) => <input id={id} value={version} onChange={(e) => onChange(e.target.value.trim())} />}
    </Field>
  );
}

function askText(kind: TemplateKind, os: NodeOSChoice | undefined): string {
  const on = os === undefined ? "" : ` on ${os.title}`;
  const words: Record<TemplateKind, string> = {
    kubeadm: `A version not listed${on} takes about 20 minutes`,
    talos: "A release not listed takes about 2 to 4 minutes",
    distribution: `Building the VM template${on} takes about 20 minutes`,
  };
  return words[kind];
}

export function requestName(key: string, oses?: NodeOSChoice[]): string {
  if (key === "refresh") {
    return "the weekly build";
  }
  const { dist, rest } = /^(?<dist>rke2|k3s|kubeadm|talos)-(?<rest>.+)$/u.exec(key)?.groups ?? {};
  if (dist === undefined || rest === undefined) {
    return key;
  }
  const name = distributionName(dist);
  if (dist === "talos") {
    return `${name} ${rest}`;
  }
  const parts: Partial<Record<"version" | "os", string>> =
    (dist === "kubeadm" ? /^(?<version>[^-]+)-(?<os>.+)$/u.exec(rest)?.groups : { os: rest }) ?? {};
  const { version, os } = parts;
  if (os === undefined) {
    return key;
  }
  const title = findNodeOS(oses, os)?.title ?? os;
  return version === undefined ? `${name} on ${title}` : `${name} ${version} on ${title}`;
}

function TemplateAsk({
  cls,
  talos,
  os,
  missing: missingTemplate,
  oses,
}: {
  cls: ClusterClass | undefined;
  talos: TalosReleases | undefined;
  os: NodeOSChoice | undefined;
  missing: string | undefined;
  oses: NodeOSChoice[];
}): JSX.Element | null {
  const [builds, setBuilds] = useState<TemplateBuilds>();
  const [version, setVersion] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const b = await api.templateBuilds();
        if (current) {
          setBuilds(b);
        }
      } catch {}
    }
    void load();
    return () => {
      current = false;
    };
  }, []);
  const asking = askFor(cls, talos, { os, missing: missingTemplate });
  if (builds?.allowed !== true || asking === undefined) {
    return null;
  }
  const { kind, field } = asking;
  const missing = field?.missing ?? [];
  const chosen = missing.length > 0 && !missing.includes(version) ? (missing[0] ?? "") : version;
  const valid = field === undefined || field.pattern.test(chosen);
  const req = templateBuildRequest(asking, chosen, os);
  const key = requestKey(req);
  const asked = builds.requested.includes(key) || builds.building.includes(`kubehenge-${key}`);
  let why: string | undefined;
  if (asked) {
    why = "Already requested";
  } else if (!valid) {
    why = "Pick a version first";
  }
  const ask = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.requestTemplateBuild(req);
      setBuilds(await api.templateBuilds());
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <fieldset className="group">
      <legend>Build a VM template</legend>
      <p className="muted">{askText(kind, os)}</p>
      {builds.building.length > 0 && <p className="muted">{`Building: ${builds.building.join(", ")}`}</p>}
      {builds.requested.length > 0 && (
        <p className="muted">{`Requested: ${builds.requested.map((k) => requestName(k, oses)).join(", ")}`}</p>
      )}
      {field && <VersionField field={field} version={version} chosen={chosen} onChange={setVersion} />}
      <ErrorBox message={error} />
      <div className="actions">
        <GateButton
          disabled={busy}
          reason={why}
          onClick={() => {
            void ask();
          }}
        >
          Build template
        </GateButton>
      </div>
    </fieldset>
  );
}

export function nodeOSInfo(os: NodeOSChoice, oses: NodeOSChoice[]): string {
  const from = `Minimal, from ${baseTitle(os, oses)}'s signed packages, with ${macName(os.mac)} enforcing`;
  return os.fips === true ? `${from} and FIPS mode on. The OS itself is not CMVP validated.` : `${from}.`;
}

function useCanBuildTemplates(): boolean {
  const [allowed, setAllowed] = useState(false);
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const b = await api.templateBuilds();
        if (current) {
          setAllowed(b.allowed);
        }
      } catch {}
    }
    void load();
    return () => {
      current = false;
    };
  }, []);
  return allowed;
}

function NodeOSField({ form, set, shown, cls }: StepProps & { cls: ClusterClass | undefined }): JSX.Element | null {
  const canBuild = useCanBuildTemplates();
  const oses = cls?.nodeOSes ?? [];
  const os = chosenNodeOS(form, cls);
  if (os === undefined) {
    return null;
  }
  return (
    <Field label="Node OS" error={shown("nodeOS")} hint={cpuNote(os, oses)} info={nodeOSInfo(os, oses)}>
      {(id) => (
        <select id={id} value={nodeOSKey(os)} onChange={(e) => set("nodeOS", e.target.value)}>
          {oses
            .filter((o) => choosable(o) || nodeOSKey(o) === nodeOSKey(os))
            .map((o) => {
              const needsBuilder = filled(o.noTemplate) && !canBuild && nodeOSKey(o) !== nodeOSKey(os);
              return (
                <option key={nodeOSKey(o)} value={nodeOSKey(o)} disabled={!choosable(o) || needsBuilder}>
                  {needsBuilder ? `${o.title} (admin must build)` : nodeOSLabel(o)}
                </option>
              );
            })}
        </select>
      )}
    </Field>
  );
}

export const useClassTalos = (cls: ClusterClass | undefined): TalosReleases | undefined =>
  useTalosReleases(variable(cls, "talosVersion") !== undefined);

export const probeAfter = 500;

export interface ProbeOn {
  node: string | undefined;
  bridge: string;
  vlan: string;
  families: FamilyChoice;
  gateway: string;
  prefix: number;
  gateway6: string;
  prefix6: number;
}

export function useFreeAddresses(on: ProbeOn, nodes: number, check: string[]): FreeAddresses | undefined {
  const { node, bridge, gateway, prefix, gateway6, prefix6 } = on;
  const vlan = filled(on.vlan) ? Number(on.vlan) : 0;
  const checked = check.join("\n");
  const asked = familyNames(on.families).join(",");
  const key = [node, bridge, vlan, nodes, checked, asked, gateway, prefix, gateway6, prefix6].join(" ");
  const [found, setFound] = useState<{ key: string; free: FreeAddresses }>();
  useEffect(() => {
    let current = true;
    async function probe(n: string): Promise<void> {
      try {
        const free = await api.freeAddresses(n, bridge, {
          vlan,
          nodes,
          check: checked === "" ? [] : checked.split("\n"),
          ...(asked === "IPv4" ? {} : { families: asked.split(",") }),
          ...(filled(gateway) && Number.isInteger(prefix) && { gateway, prefix }),
          ...(filled(gateway6) && Number.isInteger(prefix6) && { gateway6, prefix6 }),
        });
        if (current) {
          setFound({ key, free });
        }
      } catch {}
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    if (node !== undefined && bridge !== "" && Number.isInteger(vlan) && (nodes > 0 || checked !== "")) {
      timer = setTimeout(() => {
        void probe(node);
      }, probeAfter);
    }
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [node, bridge, vlan, nodes, checked, asked, gateway, prefix, gateway6, prefix6, key]);
  return found?.key === key ? found.free : undefined;
}

const inUseNamed = 3;

function inUse(addresses: string[]): JSX.Element | undefined {
  if (addresses.length === 0) {
    return undefined;
  }
  const more = addresses.length > inUseNamed ? ` +${addresses.length - inUseNamed}` : "";
  return (
    <span className="hint-warning">
      In use: {addresses.slice(0, inUseNamed).join(", ")}
      {more}
    </span>
  );
}

const typedVersion = (cls: ClusterClass | undefined, offered: Versions | undefined): boolean =>
  cls !== undefined && (offered === undefined || offered.versions.length === 0);

function VersionInput({
  id,
  value,
  onChange,
  cls,
  offered,
  aria,
}: {
  aria: FieldAria;
  id: string;
  value: string;
  onChange: (v: string) => void;
  cls: ClusterClass | undefined;
  offered: Versions | undefined;
}): JSX.Element {
  if (!cls) {
    return (
      <select id={id} disabled value="">
        <option value="">Choose the distribution first</option>
      </select>
    );
  }
  if (!offered || offered.versions.length === 0) {
    return (
      <input
        id={id}
        value={value}
        onChange={(e) => onChange(e.target.value.trim())}
        aria-describedby={aria["aria-describedby"]}
        aria-invalid={aria["aria-invalid"]}
      />
    );
  }
  return (
    <select
      id={id}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      aria-describedby={aria["aria-describedby"]}
      aria-invalid={aria["aria-invalid"]}
    >
      <option value="" disabled>
        Choose…
      </option>
      {offered.versions.map((v) => (
        <option key={v} value={v}>
          {versionLabel(v, offered.stable)}
        </option>
      ))}
    </select>
  );
}

export interface StepProps {
  form: Form;
  set: <K extends keyof Form>(k: K, v: Form[K]) => void;
  shown: (k: FieldKey) => string | undefined;
}

function StartFromField({
  from,
  starts,
  onChoose,
  namespaced,
}: {
  from: string;
  starts: Cluster[];
  onChoose: (key: string) => void;
  namespaced: boolean;
}): JSX.Element | null {
  if (starts.length === 0) {
    return null;
  }
  return (
    <Field label="Start from">
      {(id) => (
        <select id={id} value={from} onChange={(e) => onChoose(e.target.value)}>
          <option value="">Defaults</option>
          {starts.map((c) => (
            <option key={clusterKey(c)} value={clusterKey(c)}>
              {namespaced ? clusterKey(c) : c.name}
            </option>
          ))}
        </select>
      )}
    </Field>
  );
}

const distributionInfo =
  "kubeadm is upstream Kubernetes. RKE2 suits compliance, k3s is light, Talos is immutable with no shell.";

const tickedKeys = [
  "registry",
  "servicesBackups",
  "servicesMetrics",
  "servicesLogs",
  "servicesArgocd",
  "servicesScanning",
  "beforeTicks",
  "monitoring",
  "logs",
  "gitops",
  "controlPlaneMachine",
] as const;

function ServicesFields({ form, set, shown }: StepProps): JSX.Element {
  return (
    <>
      <p className="warning">
        Other clusters keep using its name and address. Changing them later means changing every cluster.
      </p>
      <ServiceTicks
        ticks={ticksOf(form)}
        onChange={(t) => {
          const next = withTicks(form, t);
          for (const key of tickedKeys) {
            if (next[key] !== form[key]) {
              set(key, next[key]);
            }
          }
        }}
      />
      {(form.servicesLogs || form.servicesArgocd) && (
        <p className="warning">Its administrators can read all shared logs and deploy through shared Argo CD.</p>
      )}
      {form.registry && (
        <Field label="Registry size, GiB" error={shown("registryGiB")}>
          {(id) => (
            <input
              id={id}
              type="number"
              min={5}
              value={shownNumber(form.registryGiB)}
              onChange={(e) => set("registryGiB", typedNumber(e.target.value))}
            />
          )}
        </Field>
      )}
      {form.servicesBackups && (
        <Field label="Backup store size, GiB" error={shown("backupsGiB")}>
          {(id) => (
            <input
              id={id}
              type="number"
              min={5}
              value={shownNumber(form.backupsGiB)}
              onChange={(e) => set("backupsGiB", typedNumber(e.target.value))}
            />
          )}
        </Field>
      )}
      <Field label="DNS name, optional" error={shown("servicesHostname")}>
        {(id) => (
          <input
            id={id}
            value={form.servicesHostname}
            onChange={(e) => set("servicesHostname", e.target.value.trim())}
          />
        )}
      </Field>
    </>
  );
}

export function GeneralStep({
  form,
  set,
  shown,
  classes,
  cls,
  offered,
  talos,
  onChooseClass,
  namespaces,
  onChooseNamespace,
  onTypeNamespace,
  starts,
  onChooseFrom,
  growthWarning,
}: StepProps & {
  classes: ClusterClass[];
  cls: ClusterClass | undefined;
  offered: Versions | undefined;
  talos?: TalosReleases | undefined;
  onChooseClass: (name: string) => void;
  namespaces: string[];
  onChooseNamespace: (namespace: string) => void;
  onTypeNamespace: (namespace: string) => void;
  starts: Cluster[];
  onChooseFrom: (key: string) => void;
  growthWarning?: string | undefined;
}): JSX.Element {
  const runs = forRelease(offered, talos, form.talosVersion);
  const typed = typedVersion(cls, runs);
  const unlisted = runs?.error;
  const note = filled(form.versionNote) ? form.versionNote : undefined;
  const versionHint = typed ? `Like ${versionExamples[cls?.distribution ?? ""] ?? "v1.36.5"}` : note;
  return (
    <>
      <StartFromField
        from={form.from}
        starts={form.servicesHost ? [] : starts}
        onChoose={onChooseFrom}
        namespaced={namespaces.length > 1}
      />
      {namespaces.length > 0 && (
        <Field label="Namespace">
          {(id) => (
            <select
              id={id}
              value={form.newNamespace ? newNamespaceChoice : form.namespace}
              onChange={(e) => onChooseNamespace(e.target.value)}
            >
              {namespaces.map((ns) => (
                <option key={ns} value={ns}>
                  {ns}
                </option>
              ))}
              <hr />
              <option value={newNamespaceChoice}>New namespace</option>
            </select>
          )}
        </Field>
      )}
      {form.newNamespace && (
        <Field label="New namespace name" error={shown("namespace")}>
          {(id) => (
            <input
              id={id}
              value={form.namespace}
              maxLength={maxNamespaceName}
              onChange={(e) => onTypeNamespace(e.target.value.trim())}
            />
          )}
        </Field>
      )}
      <Field label="Name" error={shown("name")}>
        {(id) => (
          <input
            id={id}
            value={form.name}
            maxLength={maxClusterName}
            onChange={(e) => set("name", e.target.value.trim())}
          />
        )}
      </Field>
      {form.servicesHost && <ServicesFields form={form} set={set} shown={shown} />}
      <Field label="Distribution" error={shown("class")} info={distributionInfo}>
        {(id) => (
          <select id={id} value={form.className} onChange={(e) => onChooseClass(e.target.value)}>
            <option value="" disabled>
              Choose…
            </option>
            {classes.map((c) => (
              <option key={c.name} value={c.name}>
                {c.distribution === "talos"
                  ? `${distributionName(c.distribution)} (recommended)`
                  : distributionName(c.distribution)}
              </option>
            ))}
          </select>
        )}
      </Field>
      <NodeOSField form={form} set={set} shown={shown} cls={cls} />
      {variable(cls, "talosVersion") !== undefined && (
        <Field label="Talos release" error={shown("talosVersion")} hint={talosReleaseHint(talos)}>
          {(id) => (
            <TalosReleaseSelect
              id={id}
              value={form.talosVersion}
              releases={talos}
              onChange={(v) => set("talosVersion", v)}
            />
          )}
        </Field>
      )}
      <Field
        label="Kubernetes version"
        error={shown("version")}
        hint={versionHint}
        info={typed && filled(unlisted) ? sentence(unlisted) : undefined}
      >
        {(id, aria) => (
          <VersionInput
            id={id}
            value={form.version}
            onChange={(v) => set("version", v)}
            cls={cls}
            offered={runs}
            aria={aria}
          />
        )}
      </Field>
      <TemplateAsk
        cls={cls}
        talos={talos}
        os={chosenNodeOS(form, cls)}
        missing={templateMissing(form, cls)}
        oses={classes.flatMap((c) => c.nodeOSes ?? [])}
      />
      <Field
        label="Control-plane nodes"
        hint={form.controlPlaneReplicas === 1 ? "One has no high availability" : undefined}
      >
        {(id) => (
          <select
            id={id}
            value={form.controlPlaneReplicas}
            onChange={(e) => set("controlPlaneReplicas", Number(e.target.value))}
          >
            {controlPlaneSizes.map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        )}
      </Field>
      <WorkerFields form={form} set={set} shown={shown} cls={cls} growthWarning={growthWarning} />
      {variable(cls, nodeNamePrefixVariable) !== undefined && (
        <details className="advanced" open={shown("nodeNamePrefix") === undefined ? undefined : true}>
          <summary>Node names</summary>
          <Field label="Name prefix" error={shown("nodeNamePrefix")}>
            {(id) => (
              <input
                id={id}
                value={form.nodeNamePrefix}
                maxLength={maxClusterName}
                placeholder={form.name || undefined}
                onChange={(e) => set("nodeNamePrefix", e.target.value.trim())}
              />
            )}
          </Field>
        </details>
      )}
    </>
  );
}

const ownNetworks: Record<string, string> = { talos: "flannel" };

const exampleFirst = 21;
const exampleLast = 29;
const exampleRangeFirst = 100;
const exampleRangeLast = 120;

const defaultPodsIPv6 = "fd5e:4b1c:9a20::/56";
const defaultServicesIPv6 = "fd5e:4b1c:9a21::/112";

function FamilyFields({
  family,
  shownFamilies,
  form,
  set,
  shown,
  inUse: busy,
  full,
  first,
  last,
}: StepProps & {
  family: Family;
  shownFamilies: number;
  inUse: JSX.Element | undefined;
  full: string | undefined;
  first: string;
  last: string;
}): JSX.Element {
  const [addresses, prefix, gateway] =
    family === "IPv6"
      ? (["addresses6", "prefix6", "gateway6"] as const)
      : (["addresses", "prefix", "gateway"] as const);
  const label = (plain: string): string => familyFieldLabel(plain, family, shownFamilies);
  const none =
    full === undefined || filled(form[addresses]) ? undefined : (
      <span className="hint-warning">No free addresses found in {full}</span>
    );
  return (
    <>
      <Field
        label={label("Node addresses")}
        hint={busy ?? none ?? `Ranges like ${first}-${last}, networks or addresses`}
        error={shown(addresses)}
      >
        {(id) => <textarea id={id} rows={3} value={form[addresses]} onChange={(e) => set(addresses, e.target.value)} />}
      </Field>
      <Field label={label("Prefix length")} error={shown(prefix)}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={1}
            max={bitsOf(family)}
            value={shownNumber(form[prefix])}
            onChange={(e) => set(prefix, typedNumber(e.target.value))}
          />
        )}
      </Field>
      <Field label={label("Gateway")} error={shown(gateway)}>
        {(id) => <input id={id} value={form[gateway]} onChange={(e) => set(gateway, e.target.value.trim())} />}
      </Field>
    </>
  );
}

function optionalRange(unit: string, s: Schema | undefined): string {
  return s?.minimum !== undefined && s.maximum !== undefined
    ? `Optional. ${unit}, ${s.minimum} to ${s.maximum}`
    : `Optional. ${unit}`;
}

function VlanField({ form, set, shown }: StepProps): JSX.Element {
  return (
    <Field
      label="VLAN tag"
      hint={shown("vlan") === undefined ? "Optional, 1 to 4094" : undefined}
      error={shown("vlan")}
    >
      {(id) => (
        <input
          id={id}
          inputMode="numeric"
          maxLength={String(maxVLAN).length}
          value={form.vlan}
          onChange={(e) => set("vlan", e.target.value.trim())}
        />
      )}
    </Field>
  );
}

function InterfaceFields({
  form,
  set,
  shown,
  cls,
  datacenter,
}: StepProps & { cls: ClusterClass | undefined; datacenter: DatacenterFirewallState | undefined }): JSX.Element {
  const network = variable(cls, "network")?.properties;
  return (
    <>
      {network?.["mtu"] === undefined ? null : (
        <Field
          label="MTU"
          hint={shown("mtu") === undefined ? optionalRange("Bytes", network["mtu"]) : undefined}
          error={shown("mtu")}
        >
          {(id) => (
            <input
              id={id}
              inputMode="numeric"
              maxLength={String(maxMTU).length}
              value={form.mtu}
              onChange={(e) => set("mtu", e.target.value.trim())}
            />
          )}
        </Field>
      )}
      {network?.["queues"] === undefined ? null : (
        <Field
          label="Multiqueue"
          hint={shown("queues") === undefined ? optionalRange("Queues", network["queues"]) : undefined}
          error={shown("queues")}
        >
          {(id) => (
            <input
              id={id}
              inputMode="numeric"
              maxLength={String(maxQueues).length}
              value={form.queues}
              onChange={(e) => set("queues", e.target.value.trim())}
            />
          )}
        </Field>
      )}
      {variable(cls, "firewall") === undefined ? null : (
        <FirewallField
          value={firewallFieldsOf(form)}
          onChange={(f) => {
            set("firewall", f.on);
            set("firewallServing", f.serving);
            set("firewallPorts", f.ports);
          }}
          groups={form.securityGroups}
          onGroups={(s) => set("securityGroups", s)}
          portsError={shown("firewallPorts")}
          groupsError={shown("securityGroups")}
          datacenter={datacenter}
        />
      )}
    </>
  );
}

function RegistryGroup({ form, set, shown, cls }: StepProps & { cls: ClusterClass | undefined }): JSX.Element | null {
  const offered = ["registryMirrors", "trustedCAs", "releaseMirror"].some((k) => variable(cls, k) !== undefined);
  if (!offered) {
    return null;
  }
  return (
    <>
      {variable(cls, "registryMirrors") && (
        <MirrorFields
          value={form.registryMirrors}
          onChange={(rows) => set("registryMirrors", rows)}
          error={shown("registryMirrors")}
        />
      )}
      {variable(cls, "trustedCAs") && (
        <TrustedCAField
          value={form.trustedCAs}
          onChange={(s) => set("trustedCAs", s)}
          error={shown("trustedCAs")}
          siteCA={cls?.siteCA}
        />
      )}
      {variable(cls, "releaseMirror") && (
        <ReleaseMirrorFields
          value={formReleaseMirror(form)}
          onChange={(m) => {
            if (m.url !== form.releaseMirror) {
              set("releaseMirror", m.url);
            }
            if (m.caBundle !== form.releaseMirrorCA) {
              set("releaseMirrorCA", m.caBundle);
            }
          }}
          fallback={cls === undefined ? undefined : (cls.releaseMirror ?? "")}
          errors={{ url: shown("releaseMirror"), caBundle: shown("releaseMirrorCA") }}
        />
      )}
    </>
  );
}

export function NetworkStep({
  form,
  set,
  shown,
  cls,
  bridgeOptions,
  network,
  network6,
  free,
  checked,
  datacenter,
}: StepProps & {
  cls: ClusterClass | undefined;
  bridgeOptions: Bridge[];
  network?: string | undefined;
  network6?: string | undefined;
  free?: FreeAddresses | undefined;
  checked?: FreeAddresses | undefined;
  datacenter?: DatacenterFirewallState | undefined;
}): JSX.Element {
  const fullIn = (family: Family): string | undefined => {
    const [full, searched] = family === "IPv6" ? [free?.full6, free?.network6] : [free?.full, free?.network];
    return full === true ? searched : undefined;
  };
  const cni = variable(cls, "cni");
  const fips = chosenNodeOS(form, cls)?.fips === true;
  const answering = checked?.answering ?? [];
  const endpointInUse = inUse(answering.filter((a) => a === form.endpoint));
  const nodesInUse = inUse(answering.filter((a) => a !== form.endpoint));
  const families = familiesOf(form.families);
  const examples = exampleNetworks(form, { IPv4: network, IPv6: network6 });
  const sample = (family: Family, offset: number): string => exampleAddress(family, offset, examples[family]);
  const [primary = "IPv4"] = families;
  const offersFamilies = variable(cls, "network")?.properties?.["ipFamilies"] !== undefined;
  const fold = (...keys: FieldKey[]): boolean => keys.some((k) => shown(k) !== undefined);
  return (
    <>
      <WizardGroup title="Addresses">
        <Field label="Bridge" error={shown("bridge")}>
          {(id) =>
            bridgeOptions.length > 0 ? (
              <select id={id} value={form.bridge} onChange={(e) => set("bridge", e.target.value)}>
                <option value="" disabled>
                  Choose…
                </option>
                {bridgeOptions.map((b) => (
                  <option key={b.bridge} value={b.bridge} disabled={!b.usable}>
                    {bridgeLabel(b)}
                    {b.usable ? "" : " (no SDN.Use)"}
                  </option>
                ))}
              </select>
            ) : (
              <input
                id={id}
                value={form.bridge}
                onChange={(e) => set("bridge", e.target.value.trim())}
                placeholder="vmbr0"
              />
            )
          }
        </Field>
        <Field
          label="API address"
          hint={endpointInUse ?? "A free address outside the node addresses"}
          error={shown("endpoint")}
        >
          {(id) => <input id={id} value={form.endpoint} onChange={(e) => set("endpoint", e.target.value.trim())} />}
        </Field>
        {families.map((family) => (
          <FamilyFields
            key={family}
            family={family}
            shownFamilies={families.length}
            form={form}
            set={set}
            shown={shown}
            inUse={nodesInUse}
            full={fullIn(family)}
            first={sample(family, exampleFirst)}
            last={sample(family, exampleLast)}
          />
        ))}
      </WizardGroup>
      <WizardGroup title="Cluster network">
        {cni && (
          <Field label="Pod network" hint="Fixed once the cluster exists" error={shown("cni")}>
            {(id) => (
              <select id={id} value={form.cni} onChange={(e) => set("cni", e.target.value)}>
                <option value="" disabled>
                  Choose…
                </option>
                {(cni.enum ?? []).map((v) => (
                  <option key={String(v)} value={String(v)} disabled={fips && v !== fipsCNI}>
                    {cniName(String(v))}
                    {v === ownNetworks[cls?.distribution ?? ""]
                      ? ` (${distributionName(cls?.distribution ?? "")}'s own)`
                      : ""}
                  </option>
                ))}
              </select>
            )}
          </Field>
        )}
        {variable(cls, "loadBalancer") && (
          <LoadBalancerFields
            distribution={cls?.distribution}
            rangeOffered={!form.loadBalancerPicked}
            example={`${sample(primary, exampleRangeFirst)}-${sample(primary, exampleRangeLast)}`}
            families={form.families}
            value={formLoadBalancerValue(form)}
            errors={{
              addresses: shown("loadBalancerAddresses"),
              asn: shown("loadBalancerAsn"),
              peers: shown("loadBalancerPeers"),
              routerID: shown("loadBalancerRouterID"),
            }}
            onChange={(patch) => {
              setLoadBalancer(set, patch, form.loadBalancerPicked);
            }}
            password={
              <Field label={passwordLabel} hint={passwordInfo} error={shown("loadBalancerPassword")}>
                {(id) => (
                  <input
                    id={id}
                    type="password"
                    autoComplete="new-password"
                    spellCheck={false}
                    value={form.loadBalancerPassword}
                    onChange={(e) => set("loadBalancerPassword", e.target.value)}
                  />
                )}
              </Field>
            }
          />
        )}
      </WizardGroup>
      <AdvancedGroup
        problem={fold(
          "vlan",
          "mtu",
          "queues",
          "firewallPorts",
          "securityGroups",
          "dnsServers",
          "searchDomains",
          "ntpServers",
          "pods",
          "services",
          "registryMirrors",
          "trustedCAs",
          "releaseMirror",
          "releaseMirrorCA",
        )}
      >
        <VlanField form={form} set={set} shown={shown} />
        {offersFamilies && (
          <FamiliesField
            value={form.families}
            hint="Fixed once the cluster exists"
            onChoose={(choice) => {
              set("families", choice);
            }}
          />
        )}
        <RangeFields form={form} set={set} shown={shown} cls={cls} />
        <Field label="DNS servers" error={shown("dnsServers")}>
          {(id) => <input id={id} value={form.dnsServers} onChange={(e) => set("dnsServers", e.target.value)} />}
        </Field>
        <Field label="Search domains" error={shown("searchDomains")}>
          {(id) => <input id={id} value={form.searchDomains} onChange={(e) => set("searchDomains", e.target.value)} />}
        </Field>
        <Field label="Time servers" hint="Optional, separated by commas" error={shown("ntpServers")}>
          {(id) => <input id={id} value={form.ntpServers} onChange={(e) => set("ntpServers", e.target.value)} />}
        </Field>
        <InterfaceFields form={form} set={set} shown={shown} cls={cls} datacenter={datacenter} />
        <RegistryGroup form={form} set={set} shown={shown} cls={cls} />
      </AdvancedGroup>
    </>
  );
}

const exampleNetworks = (
  form: Form,
  bridge: Record<Family, string | undefined>,
): Record<Family, string | undefined> => ({
  IPv4: gatewayNetwork(form.gateway, form.prefix, "IPv4") ?? bridge.IPv4,
  IPv6: gatewayNetwork(form.gateway6, form.prefix6, "IPv6") ?? bridge.IPv6,
});

function exampleAddress(family: Family, offset: number, network: string | undefined): string {
  const fallback = family === "IPv4" ? `10.0.0.${offset}` : `2001:db8::${offset}`;
  return (network === undefined ? undefined : addressIn(network, offset)) ?? fallback;
}

function RangeFields({ form, set, shown, cls }: StepProps & { cls: ClusterClass | undefined }): JSX.Element {
  const families = familiesOf(form.families);
  const dual = families.length > 1;
  const defaultRanges = (annotation: string, v6: string): string | undefined =>
    families
      .map((f) => (f === "IPv4" ? cls?.annotations?.[annotation] : v6))
      .filter((r) => r !== undefined)
      .join(", ") || undefined;
  const rangeHint =
    form.cni === "cilium" ? "Leave empty to choose one clear of other clusters" : "Leave empty to choose a free one";
  return (
    <>
      <Field label={dual ? "Pod ranges" : "Pod range"} hint={rangeHint} error={shown("pods")}>
        {(id) => (
          <input
            id={id}
            value={form.pods}
            placeholder={defaultRanges("kubehenge.dev/default-pods", defaultPodsIPv6)}
            onChange={(e) => set("pods", e.target.value)}
          />
        )}
      </Field>
      <Field label={dual ? "Service ranges" : "Service range"} hint={rangeHint} error={shown("services")}>
        {(id) => (
          <input
            id={id}
            value={form.services}
            placeholder={defaultRanges("kubehenge.dev/default-services", defaultServicesIPv6)}
            onChange={(e) => set("services", e.target.value)}
          />
        )}
      </Field>
    </>
  );
}

const machineAdvancedKeys: FieldKey[] = ["storageClasses", "timeouts", "hostOutageGrace", "vmIDRange", "etcdQuotaGiB"];

type MachinesProps = StepProps & {
  attempted?: boolean;
  refusal?: string | undefined;
  cls: ClusterClass | undefined;
  usableStorages: Storage[];
  placed: boolean;
  haOffered: boolean;
  snapshots: { offered: boolean; problem: string | undefined };
  haGroups: boolean;
  nodes: PveNode[];
  rules: HARulesRead;
};

function CreateTimeouts({
  form,
  set,
  cls,
  open,
}: Pick<MachinesProps, "form" | "set" | "cls"> & { open: true | undefined }): JSX.Element {
  return (
    <details className="advanced" open={open}>
      <summary>Node timeouts</summary>
      <h4 className="subsection">Control planes</h4>
      <NodeTimeoutFields
        value={form.controlPlaneTimeouts}
        onChange={(v) => set("controlPlaneTimeouts", v)}
        fallback={cls?.controlPlaneTimeouts}
      />
      <h4 className="subsection">Workers</h4>
      <NodeTimeoutFields
        value={form.workerTimeouts}
        onChange={(v) => set("workerTimeouts", v)}
        fallback={cls?.workerTimeouts}
      />
    </details>
  );
}

function MachinesAdvanced({ props }: { props: MachinesProps }): JSX.Element {
  const { form, set, shown, cls, usableStorages, haOffered, snapshots, haGroups, attempted = false, refusal } = props;
  return (
    <AdvancedGroup
      problem={
        machineAdvancedKeys.some((k) => shown(k) !== undefined) ||
        snapshotsProblems("Machines", form, snapshots).volumeSnapshots !== undefined ||
        refusal !== undefined ||
        (attempted && shown("nodeCustomisation") !== undefined)
      }
    >
      {variable(cls, storageClassesVariable) !== undefined && (
        <StorageClassesField
          rows={form.storageClasses}
          storages={usableStorages}
          error={shown("storageClasses")}
          onChange={(rows) => set("storageClasses", rows)}
        />
      )}
      <CreateTimeouts form={form} set={set} cls={cls} open={shown("timeouts") === undefined ? undefined : true} />
      {variable(cls, graceVariable) !== undefined && (
        <HostOutageField
          value={form.hostOutageGrace}
          onChange={(minutes) => set("hostOutageGrace", minutes)}
          problem={shown("hostOutageGrace")}
        />
      )}
      <VMIDRangeStep
        cls={cls}
        value={form.vmIDRange}
        onChange={(range) => set("vmIDRange", range)}
        problem={shown("vmIDRange")}
      />
      {haOffered && <HAField checked={form.proxmoxHA} onChange={(on) => set("proxmoxHA", on)} />}
      {snapshots.offered && (
        <SnapshotsField
          checked={form.volumeSnapshots}
          onChange={(on) => set("volumeSnapshots", on)}
          problem={snapshots.problem}
        />
      )}
      {haGroups && <HAGroupsField checked={form.haGroups} onChange={(on) => set("haGroups", on)} />}
      {variable(cls, "etcd") !== undefined && (
        <Field
          label="Database limit (GiB)"
          hint="Lowering it later needs every database under 60% of it."
          error={shown("etcdQuotaGiB")}
        >
          {(id) => (
            <input
              id={id}
              type="number"
              min={minEtcdQuotaGiB}
              max={maxEtcdQuotaGiB}
              step={1}
              value={shownNumber(form.etcdQuotaGiB)}
              onChange={(e) => set("etcdQuotaGiB", typedNumber(e.target.value))}
            />
          )}
        </Field>
      )}
      {variable(cls, "workerNodes") !== undefined && mostWorkers(form) > 0 && (
        <NodeSettingsFields
          value={form.workerNodes}
          onChange={(v) => set("workerNodes", v)}
          showAll={attempted}
          workers
        />
      )}
      {variable(cls, "nodeCustomisation") !== undefined && (
        <NodeCustomisationFields
          value={form.nodeCustomisation}
          onChange={(v) => set("nodeCustomisation", v)}
          talos={cls?.distribution === "talos"}
          showAll={attempted}
          refusal={refusal}
        />
      )}
    </AdvancedGroup>
  );
}

export function MachinesStep(props: MachinesProps): JSX.Element {
  const { form, set, shown, cls, usableStorages, placed, nodes, rules } = props;
  return (
    <>
      <Field
        label="Storage"
        error={shown("storage")}
        hint={createRoom(form, nodes, usableStorages).diskWarning ?? volumeWorkersWarning(form, nodes, usableStorages)}
      >
        {(id) => (
          <select id={id} value={form.storage} onChange={(e) => set("storage", e.target.value)}>
            <option value="" disabled>
              Choose…
            </option>
            {usableStorages.map((s) => (
              <option key={s.storage} value={s.storage}>
                {s.storage}
                {s.total > 0 ? ` (${bytes(s.avail)} free${s.shared ? ", shared" : ""})` : ""}
              </option>
            ))}
          </select>
        )}
      </Field>
      {placed && (
        <PlacementFields
          value={form.place}
          onChange={(p) => set("place", p)}
          problem={shown("placement")}
          warning={memoryNodeWarning(form, nodes)}
          nodes={nodes}
          rules={rules}
        />
      )}
      <div className="machine-row">
        <MachineFields
          label="Control plane"
          value={form.controlPlaneMachine}
          min={machineLeast(form, cls, "controlPlaneMachine")}
          error={shown("controlPlaneMachine")}
          onChange={(m) => set("controlPlaneMachine", m)}
          note={addonRaise(form, cls, "controlPlaneMachine")}
          inGiB
        />
        <MachineFields
          label="Workers"
          value={form.workerMachine}
          min={machineLeast(form, cls, "workerMachine")}
          error={shown("workerMachine")}
          onChange={(m) => set("workerMachine", m)}
          note={addonRaise(form, cls, "workerMachine")}
          inGiB
        />
      </div>
      <MachinesAdvanced props={props} />
    </>
  );
}

export function IdentityStep({
  form,
  set,
  canTrust,
  showAll,
}: Omit<StepProps, "shown"> & { canTrust: boolean | undefined; showAll: boolean }): JSX.Element {
  return (
    <fieldset className="group">
      <legend>Identity providers</legend>
      <OIDCProviders
        initial={form.oidc}
        fixed={canTrust === false}
        showAll={showAll}
        onChange={(v) => set("oidc", v)}
      />
    </fieldset>
  );
}
