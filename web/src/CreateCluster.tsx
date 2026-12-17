import { useEffect, useRef, useState, type JSX, type KeyboardEvent } from "react";

import { AddOnsStep, PoliciesStep } from "./AddOnsStep";
import { api, bridgesOf, dnsOf } from "./api";
import { blockOf, GateButton, Reason } from "./blocked";
import { clusterPath } from "./cluster-paths";
import {
  bridgeMtuProblems,
  bridgeNodeProblems,
  gatewayProblems,
  classBridges,
  classStorages,
  createRoom,
  spreadOver,
  csiOffer,
  capacityProblems,
  csiProblems,
  fieldProblems,
  snapshotsOffer,
  snapshotsProblems,
  newForm,
  offeredBridges,
  offeredStorages,
  pendingCredentials,
  problems,
  request,
  rowsByStep,
  steps,
  summary,
  changedRows,
  variable,
  versionsNodeOS,
  addressesOf,
  bridgeNetwork,
  bridgeOf,
  nodesNeeded,
  backupsWait,
  snapshotsWait,
  keyWaitText,
  snapshotsWaitText,
  withBackupChoices,
  withBridgeNetwork,
  withSiteDefaults,
  withFreeAddresses,
  withClass,
  chosenNamespace,
  namespaceOf,
  namespaceProblem,
  newNamespaceChoice,
  withNamespace,
  withNewNamespace,
  withRoom,
  withTalosRelease,
  withSiteZone,
  type FieldKey,
  type Form,
  type Step,
} from "./create-form";
import { ConfirmStep, namespaceRefusal, useCreateCheck, useNamespaceCheck } from "./CreateCheck";
import { GeneralStep, IdentityStep, MachinesStep, NetworkStep, useClassTalos, useFreeAddresses } from "./CreateSteps";
import { DiscardDialog, useDiscardPrompt } from "./Discard";
import { useDatacenterFirewall } from "./Firewall";
import { useFleet } from "./fleet";
import { offersHA, offersHAGroups, useHARules } from "./Placement";
import { navigate, pushQuery, replaceQuery, useQuery } from "./router";
import { clusterKey, fromCluster, startable, startKeys, withOfferedVersion } from "./start-from";
import type { Block, Bridge, Cluster, ClusterClass, CreateRequest, NodeDNS, PveNode, Storage, Versions } from "./types";
import { CopiedFrom, Detail, ErrorBox, ReadError, errorMessage, filled, siteZoneOf, sole, useOpenAtTop } from "./ui";
import { record } from "./values";

const customisationRefusal = (error: string | undefined): string | undefined =>
  error !== undefined && /node customisation|nodeCustomisation/iu.test(error) ? error : undefined;

const checkRefusal = (
  error: string | undefined,
  checked: ReturnType<typeof useCreateCheck>,
  of: { form: Parameters<typeof request>[0]; cls: Parameters<typeof request>[1] | undefined },
): string | undefined =>
  customisationRefusal(error ?? (of.cls ? checked.refusalOf(request(of.form, of.cls)) : undefined));

function enterMovesOn(e: KeyboardEvent<HTMLElement>): boolean {
  const t = e.target;
  return (
    e.key === "Enter" &&
    !e.shiftKey &&
    t instanceof HTMLInputElement &&
    !["checkbox", "radio", "button", "submit", "file"].includes(t.type) &&
    t.getAttribute("role") !== "combobox" &&
    t.closest("dialog") === null
  );
}

const isFormKey = (k: string, f: Form): k is keyof Form => k in f;

const requestOf = (form: Form, cls: ClusterClass | undefined): CreateRequest | undefined =>
  cls ? request(form, cls) : undefined;

function networkRefusalOf(
  step: Step,
  refusal: { asked: string; message: string } | undefined,
  key: string,
): string | undefined {
  return step === "Network" && refusal?.asked === key ? refusal.message : undefined;
}

const goTo = (s: Step): void => {
  pushQuery("step", s.toLowerCase());
};

function shownStep(query: string | null, form: Form, cls: ClusterClass | undefined): Step {
  const wanted = steps.find((s) => s.toLowerCase() === query) ?? "General";
  const complete = steps.slice(0, steps.indexOf(wanted)).every((p) => problems(p, form, cls).length === 0);
  return complete ? wanted : "General";
}

function confirmRowsOf(
  of: { form: Form; cls: ClusterClass | undefined; touched: ReadonlySet<string> },
  offered: Parameters<typeof summary>[2],
): (ReturnType<typeof changedRows> & { step: Step })[] | undefined {
  const { form, cls, touched } = of;
  if (cls === undefined) {
    return undefined;
  }
  const defaults = summary(withDefaults(form, cls, touched), cls, offered);
  return rowsByStep(summary(form, cls, offered)).map((g) => {
    const { changed, rest } = changedRows(g.rows, defaults);
    return { step: g.step, changed, rest };
  });
}

function withDefaults(form: Form, cls: ClusterClass, touched: ReadonlySet<string>): Form {
  const fresh = withClass(newForm(), cls, () => false);
  const base: Form = { ...form };
  for (const k of new Set<string>([...touched, ...(filled(form.from) ? startKeys : [])])) {
    if (isFormKey(k, fresh)) {
      Object.assign(base, { [k]: fresh[k] });
    }
  }
  return base;
}

const versionsKey = (distribution: string, nodeOS: string | undefined): string =>
  nodeOS === undefined ? distribution : `${distribution} ${nodeOS}`;

const noNetwork: ReturnType<typeof bridgeNetwork> = {};

const raising = new Set<keyof Form>([
  "controlPlaneReplicas",
  "workerReplicas",
  "workerAutoscale",
  "workerMax",
  "headlamp",
  "monitoring",
  "podSecurity",
  "istio",
  "cni",
  "clusterMesh",
  "loadBalancer",
  "rancherInstall",
  "rancherRegister",
  "backups",
  "certificates",
  "logs",
  "gitops",
]);

const haControlPlanes = 3;

const copiedLabels: Partial<Record<keyof Form, string>> = {
  version: "Kubernetes version",
  nodeOS: "Node OS",
  controlPlaneReplicas: "Control-plane nodes",
  workerReplicas: "Workers",
  bridge: "Bridge",
  vlan: "VLAN tag",
  mtu: "MTU",
  queues: "Multiqueue",
  prefix: "Prefix length",
  gateway: "Gateway",
  dnsServers: "DNS servers",
  searchDomains: "Search domains",
  ntpServers: "Time servers",
  storage: "Storage",
  cni: "Pod network",
  loadBalancer: "Load balancer",
};

function copiedFields(form: Form): string[] {
  const fresh = newForm();
  return Object.entries(copiedLabels).flatMap(([key, label]) =>
    isCopiedKey(key) && startKeys.has(key) && JSON.stringify(form[key]) !== JSON.stringify(fresh[key]) ? [label] : [],
  );
}

function storageOf(entered: Form, usable: Storage[]): string {
  return filled(entered.storage) ? entered.storage : (sole(usable.map((s) => s.storage)) ?? "");
}

function lacksSharedKey(
  sharedKeys: Record<string, boolean>,
  namespace: string,
  sessionNamespace: string | undefined,
): boolean {
  return sharedKeys[namespace || (sessionNamespace ?? "")] === false;
}

function copiedContext(form: Form, from: Cluster | undefined): { from: string; labels: string[] } | undefined {
  return from === undefined ? undefined : { from: from.name, labels: copiedFields(form) };
}

function isCopiedKey(key: string): key is keyof Form {
  return Object.hasOwn(copiedLabels, key);
}

function createLabelOf(room: ReturnType<typeof createRoom>): string {
  if (room.nodeWarning !== undefined) {
    return "Create and wait";
  }
  return room.diskWarning === undefined ? "Create" : "Create anyway";
}

function controlPlanesFor(entered: Form, nodes: PveNode[], kept: boolean): number {
  if (kept || spreadOver(nodes, entered) < haControlPlanes) {
    return entered.controlPlaneReplicas;
  }
  return haControlPlanes;
}

function createBlockOf(cls: ClusterClass | undefined, all: readonly ClusterClass[]): Block | undefined {
  if (cls !== undefined) {
    return blockOf(cls.blocked, "create");
  }
  if (all.every((c) => blockOf(c.blocked, "create") !== undefined)) {
    return blockOf(all[0]?.blocked, "create");
  }
  return undefined;
}

function CreateNotice({ block }: { block: Block | undefined }): JSX.Element | null {
  return block === undefined ? null : (
    <p className="warning">
      <Reason block={block} />
    </p>
  );
}

function CreateButton({
  blocked,
  block,
  label,
  onCreate,
}: {
  blocked: boolean;
  block: Block | undefined;
  label: string;
  onCreate: () => void;
}): JSX.Element {
  return (
    <GateButton className="primary" write disabled={blocked} reason={block?.why} onClick={onCreate}>
      {label}
    </GateButton>
  );
}

const registers = (on: boolean, seen: boolean, chosen: boolean): boolean => on && (seen || chosen);

type StepState = "current" | "done" | "error" | "todo";

const stepDescription: Record<StepState, string | undefined> = {
  current: undefined,
  done: "Done",
  error: "Needs attention",
  todo: undefined,
};

function stepState(before: boolean, open: boolean, attempted: boolean): StepState {
  if (open) {
    return attempted ? "error" : "todo";
  }
  return before ? "done" : "todo";
}

function FillFirst({ form, cls }: { form: Form; cls: ClusterClass | undefined }): JSX.Element | null {
  const first = steps.findIndex((p) => problems(p, form, cls).length > 0);
  return first === -1 || first >= steps.length - 1 ? null : (
    <p className="action-reason">{`Fill in ${steps[first]} first`}</p>
  );
}

function useNewNamespaceRefusal(
  entered: Form,
  namespaces: string[],
  refused: { name: string; message: string } | undefined,
): string {
  const asked =
    entered.newNamespace &&
    namespaceProblem(entered.namespace) === undefined &&
    !namespaces.includes(entered.namespace);
  const checked = useNamespaceCheck(asked ? entered.namespace : undefined);
  return checked || (refused?.name === entered.namespace ? refused.message : "");
}

function createButtonLabel(busy: boolean, making: boolean, idle: string): string {
  if (!busy) {
    return idle;
  }
  return making ? "Making namespace…" : "Creating…";
}

export function CreateCluster({
  canTrust,
  namespaces,
}: {
  canTrust?: boolean | undefined;
  namespaces: string[];
}): JSX.Element {
  const fleet = useFleet();
  const [classes, setClasses] = useState<ClusterClass[]>([]);
  const [bridgesByNode, setBridgesByNode] = useState<Record<string, Bridge[]>>({});
  const [dnsByNode, setDNSByNode] = useState<Record<string, NodeDNS>>({});
  const [storages, setStorages] = useState<Storage[]>([]);
  const [clusters, setClusters] = useState<Cluster[]>([]);
  const [nodes, setNodes] = useState<PveNode[]>([]);
  const [sharedKeys, setSharedKeys] = useState<Record<string, boolean>>({});
  const [sessionNamespace, setSessionNamespace] = useState<string>();
  const rules = useHARules();
  const datacenterFirewall = useDatacenterFirewall();
  const wizardStep = useQuery("step");
  const [error, setError] = useState<string>();
  const [readError, setReadError] = useState<string>();
  const failedReads = useRef<(() => Promise<void>)[]>([]);
  const readAgain = async (): Promise<void> => {
    const again = failedReads.current;
    failedReads.current = [];
    setReadError(undefined);
    await Promise.all(again.map(async (load) => load()));
  };
  const [reasons, setReasons] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [making, setMaking] = useState(false);
  const [refusedNamespace, setRefusedNamespace] = useState<{ name: string; message: string }>();
  const [created, setCreated] = useState<Cluster>();
  const [entered, setEntered] = useState<Form>(newForm);
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set());
  const [attempted, setAttempted] = useState<ReadonlySet<Step>>(new Set());
  const discard = useDiscardPrompt(touched.size > 0 && created === undefined);
  const cls = classes.find((c) => c.name === entered.className);
  const createBlock = createBlockOf(cls, classes);
  const kept = (k: keyof Form): boolean => touched.has(k) || (filled(entered.from) && startKeys.has(k));
  const [gatewayBase, setGatewayBase] = useState<string>();
  const set = <K extends keyof Form>(k: K, v: Form[K]): void => {
    if (k === "gateway") {
      setGatewayBase((b) => b ?? chosen.gateway);
    } else if (k === "bridge") {
      setGatewayBase(undefined);
    }
    setEntered((f) =>
      raising.has(k)
        ? withRoom({ ...f, [k]: v }, cls)
        : { ...f, [k]: v, versionNote: k === "version" ? "" : f.versionNote },
    );
    setTouched((t) => (t.has(k) ? t : new Set([...t, k])));
  };
  const [versionsBy, setVersionsBy] = useState<Record<string, Versions>>({});
  const kubeadmOS = versionsNodeOS(entered, cls);
  const offered = cls ? versionsBy[versionsKey(cls.distribution, kubeadmOS)] : undefined;
  const talos = useClassTalos(cls);

  useEffect(() => {
    let current = true;
    const store = (distribution: string, v: Versions): void => {
      if (!current) {
        return;
      }
      setVersionsBy((all) => ({ ...all, [versionsKey(distribution, kubeadmOS)]: v }));
      const first = v.stable ?? v.versions[0];
      if (filled(first)) {
        setEntered((f0) => {
          const f = withOfferedVersion(f0, v);
          return f.version && (kubeadmOS === undefined || v.versions.includes(f.version))
            ? f
            : { ...f, version: first };
        });
      }
    };
    async function loadVersions(distribution: string): Promise<void> {
      try {
        store(distribution, await api.versions(distribution, kubeadmOS));
      } catch (err) {
        store(distribution, { versions: [], error: errorMessage(err) });
      }
    }
    const d = cls?.distribution;
    if (filled(d)) {
      void loadVersions(d);
    }
    return () => {
      current = false;
    };
  }, [cls?.distribution, kubeadmOS]);

  useEffect(() => {
    async function loadClasses(): Promise<void> {
      try {
        const listed = await api.classes();
        const zone = siteZoneOf(listed);
        if (zone !== "") {
          setEntered((f) => withSiteZone(f, zone));
        }
        setClasses(listed);
      } catch (err) {
        failedReads.current.push(loadClasses);
        setReadError(errorMessage(err));
      }
    }
    async function loadStorages(): Promise<void> {
      try {
        setStorages(await api.storages());
      } catch (err) {
        failedReads.current.push(loadStorages);
        setReadError(errorMessage(err));
      }
    }
    async function loadBridges(node: string): Promise<void> {
      const [b, d] = await Promise.all([bridgesOf(node), dnsOf(node)]);
      setBridgesByNode((all) => ({ ...all, [node]: b }));
      setDNSByNode((all) => ({ ...all, [node]: d }));
    }
    async function loadNodes(): Promise<void> {
      try {
        const listed = await api.nodes();
        setNodes(listed);
        await Promise.all(listed.filter((x) => x.online).map(async ({ node }) => loadBridges(node)));
      } catch (err) {
        failedReads.current.push(loadNodes);
        setReadError(errorMessage(err));
      }
    }
    async function loadClusters(): Promise<void> {
      try {
        setClusters(await api.clusters());
      } catch {
        setClusters([]);
      }
    }
    async function loadSharedKeys(): Promise<void> {
      try {
        const s = await api.session();
        setSharedKeys({ ...s.sharedBackupKeys });
        setSessionNamespace(s.namespace);
      } catch {
        setSharedKeys({});
      }
    }
    void loadSharedKeys();
    void loadClasses();
    void loadStorages();
    void loadNodes();
    void loadClusters();
  }, []);

  const bridgeOptions = offeredBridges(bridgesByNode, classBridges(cls));
  const usableStorages = offeredStorages(storages, classStorages(cls));
  const bridge = bridgeOf(entered.bridge, bridgeOptions, bridgesByNode);
  const { net, network, network6, node } = filled(entered.vlan)
    ? noNetwork
    : bridgeNetwork(bridge, bridgesByNode, dnsByNode);
  const rancherExists = clusters.some((x) => record(x.variables["rancher"])["install"] === true);
  const formNamespace = chosenNamespace(entered, namespaces);
  const newNamespaceRefusal = useNewNamespaceRefusal(entered, namespaces, refusedNamespace);
  const siteStarted = withSiteDefaults(withTalosRelease(entered, talos, offered), cls, kept);
  const chosen: Form = withBackupChoices(
    {
      ...withBridgeNetwork(siteStarted, net, kept),
      namespace: formNamespace,
      taken: clusters
        .filter((x) => x.namespace === formNamespace || (formNamespace === "" && !entered.newNamespace))
        .map((x) => x.name),
      namespaceRefusal: newNamespaceRefusal,
      rancherExists,
      controlPlaneReplicas: controlPlanesFor(entered, nodes, kept("controlPlaneReplicas")),
      noSharedKey: lacksSharedKey(sharedKeys, namespaceOf(entered, namespaces), sessionNamespace),
      rancherRegister: registers(entered.rancherRegister, rancherExists, kept("rancherRegister")),
      bridge,
      storage: storageOf(entered, usableStorages),
    },
    cls,
    canTrust,
  );
  const probeOn = {
    node,
    bridge,
    vlan: entered.vlan,
    families: entered.families,
    gateway: gatewayBase ?? chosen.gateway,
    prefix: chosen.prefix,
    gateway6: chosen.gateway6,
    prefix6: chosen.prefix6,
  };
  const free = useFreeAddresses(probeOn, nodesNeeded(chosen), []);
  const typed = useFreeAddresses(probeOn, 0, addressesOf(entered));
  const form = withFreeAddresses(chosen, free, (k) => touched.has(k));
  const haOffered = offersHA(cls, usableStorages, form.storage);
  const csi = csiOffer({ cls, storages: usableStorages, storage: form.storage, clusters });
  const snapshots = snapshotsOffer(cls, form.storage);
  const haGroups = offersHAGroups(cls);

  const chooseClass = (name: string): void => {
    const c = classes.find((x) => x.name === name);
    setEntered((f) => withRoom(withClass(f, c, kept), c));
    setTouched((t) => new Set([...t, "class"]));
  };
  const chooseFrom = (key: string): void => {
    setGatewayBase(undefined);
    const c = clusters.find((x) => clusterKey(x) === key);
    setEntered((f) =>
      c === undefined
        ? {
            ...newForm(),
            name: f.name,
            namespace: f.namespace,
            newNamespace: f.newNamespace,
            typedNamespace: f.typedNamespace,
          }
        : withOfferedVersion(fromCluster(c, f), c.class === f.className ? offered : undefined),
    );
    setTouched((t) => new Set(["from", ...[...t].filter((k) => k === "name")]));
  };
  const chooseNamespace = (namespace: string): void => {
    setEntered((f) =>
      namespace === newNamespaceChoice ? withNewNamespace(f) : withNamespace(f, namespace, namespaceOf(f, namespaces)),
    );
  };
  const typeNamespace = (namespace: string): void => {
    setEntered((f) => ({ ...f, namespace }));
    setTouched((t) => new Set([...t, "namespace"]));
  };

  const copiedFrom = clusters.find((x) => clusterKey(x) === entered.from);
  const copied = copiedContext(form, copiedFrom);
  const step = shownStep(wizardStep, form, cls);
  const index = steps.indexOf(step);
  useEffect(() => {
    if (wizardStep !== null && wizardStep !== step.toLowerCase()) {
      replaceQuery("step", step.toLowerCase());
    }
  }, [wizardStep, step]);
  const confirmRows = confirmRowsOf(
    { form, cls, touched },
    { ha: haOffered, csi: csi.offered, snapshots: snapshots.offered, haGroups, datacenterFirewall },
  );
  const previous = steps[index - 1];
  const following = steps[index + 1];
  const byField = {
    ...fieldProblems(step, form, cls),
    ...bridgeMtuProblems(step, form, bridgeOptions),
    ...gatewayProblems(step, form, net),
    ...bridgeNodeProblems(step, form, {
      bridgesByNode,
      online: nodes.filter((x) => x.online).map((x) => x.node),
    }),
    ...capacityProblems(step, form, { nodes, storages: usableStorages }),
    ...csiProblems(step, form, csi),
    ...snapshotsProblems(step, form, snapshots),
  };
  const open = Object.values(byField);
  const room = createRoom(form, nodes, usableStorages);
  const createLabel = createLabelOf(room);
  const refused = Object.keys(capacityProblems("Machines", form, { nodes, storages: usableStorages })).length > 0;
  const shown = (k: FieldKey): string | undefined => (attempted.has(step) || touched.has(k) ? byField[k] : undefined);
  const wizardRef = useRef<HTMLDivElement>(null);
  const stepsRef = useRef<HTMLElement>(null);
  const stepHeadingRef = useRef<HTMLHeadingElement>(null);
  useOpenAtTop(step, stepsRef, stepHeadingRef);

  const checkedRequest = requestOf(form, cls);
  const checked = useCreateCheck(checkedRequest, step === "Confirm");
  const checkedKey = JSON.stringify(checkedRequest);

  const [stepRefusal, setStepRefusal] = useState<{ asked: string; message: string }>();
  const askNetwork = async (req: CreateRequest, to: Step): Promise<void> => {
    try {
      await api.checkCreate(req);
      goTo(to);
    } catch (err) {
      setStepRefusal({ asked: JSON.stringify(req), message: errorMessage(err) });
    }
  };

  const networkRefusal = networkRefusalOf(step, stepRefusal, checkedKey);
  const next = (): void => {
    if (open.length === 0) {
      if (step === "Network" && following !== undefined && checkedRequest !== undefined) {
        void askNetwork(checkedRequest, following);
        return;
      }
      if (following !== undefined) {
        goTo(following);
      }
      return;
    }
    setAttempted((a) => new Set([...a, step]));
    requestAnimationFrame(() => wizardRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
  };

  const create = async (): Promise<void> => {
    if (!cls) {
      return;
    }
    setBusy(true);
    setError(undefined);
    setReasons([]);
    let c: Cluster;
    try {
      if (form.newNamespace) {
        setMaking(true);
        await api.makeNamespace(form.namespace);
        setMaking(false);
      }
      c = await api.create(request(form, cls));
    } catch (err) {
      setMaking(false);
      setBusy(false);
      const why = namespaceRefusal(err);
      if (why === undefined) {
        setError(errorMessage(err));
        return;
      }
      setRefusedNamespace({ name: form.namespace, message: why });
      setAttempted((a) => new Set([...a, "General"]));
      goTo("General");
      requestAnimationFrame(() => wizardRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
      return;
    }
    fleet?.show(c);
    const pending = pendingCredentials(form, cls).filter((p) => p.purpose !== "backup");
    const stored = await Promise.allSettled(
      pending.map(async (p) =>
        api.storeCredential(p.purpose, { values: p.values }, { namespace: c.namespace, name: c.name }),
      ),
    );
    const failures = pending.flatMap((p, i) => {
      const s = stored[i];
      return s?.status === "rejected"
        ? [
            {
              ...p,
              message: `the ${p.label} was not stored. Add it in Options, ${p.section}.`,
              reason: errorMessage(s.reason),
            },
          ]
        : [];
    });
    if (failures.length > 0) {
      setCreated(c);
      setEntered((f) => {
        const left = { ...f };
        for (const p of failures) {
          Object.assign(left, p.forget);
        }
        return left;
      });
      setError(`Cluster created, but ${failures.map((p) => p.message).join(" Also, ")}`);
      setReasons(failures.map((p) => p.reason));
      setBusy(false);
      return;
    }
    discard.finish();
    navigate(clusterPath(c.namespace, c.name));
  };

  return (
    <section className="panel">
      <div className="toolbar">
        <h2>Create cluster</h2>
      </div>
      <div className="wizard create">
        <nav className="wizard-steps" aria-label="Steps" ref={stepsRef}>
          {steps.map((s, i) => {
            const blocked = problems(s, form, cls).length > 0;
            const waits = s === "Add-ons" && (backupsWait(form, cls) || snapshotsWait(form, cls));
            const state = i === index ? "current" : stepState(i < index, blocked || waits, attempted.has(s) || waits);
            return (
              <button
                key={s}
                type="button"
                className={s === step ? "tab active" : "tab"}
                data-state={state}
                aria-current={s === step ? "step" : undefined}
                aria-label={s}
                title={waits && state === "error" ? keyWaitText : stepDescription[state]}
                disabled={i > index && steps.slice(0, i).some((p) => problems(p, form, cls).length > 0)}
                onClick={() => goTo(s)}
              >
                {s}
              </button>
            );
          })}
        </nav>
        <FillFirst form={form} cls={cls} />
        <h3 ref={stepHeadingRef} tabIndex={-1} className="visually-hidden">
          {step}
        </h3>
        <div
          className="wizard-body"
          role="presentation"
          ref={wizardRef}
          onKeyDown={(e) => {
            if (enterMovesOn(e) && step !== "Confirm") {
              e.preventDefault();
              next();
            }
          }}
        >
          <CreateNotice block={createBlock} />
          <CopiedFrom.Provider value={copied}>
            {step === "General" && (
              <GeneralStep
                form={form}
                set={set}
                shown={shown}
                classes={classes}
                cls={cls}
                offered={offered}
                talos={talos}
                onChooseClass={chooseClass}
                namespaces={namespaces}
                onChooseNamespace={chooseNamespace}
                onTypeNamespace={typeNamespace}
                starts={startable(clusters)}
                onChooseFrom={chooseFrom}
                growthWarning={room.growthWarning}
              />
            )}
            {step === "Network" && (
              <NetworkStep
                form={form}
                set={set}
                shown={shown}
                cls={cls}
                bridgeOptions={bridgeOptions}
                network={network}
                network6={network6}
                free={free}
                checked={typed}
                datacenter={datacenterFirewall}
              />
            )}
            {step === "Machines" && (
              <MachinesStep
                form={form}
                set={set}
                shown={shown}
                cls={cls}
                usableStorages={usableStorages}
                placed={variable(cls, "allowedNodes") !== undefined}
                haOffered={haOffered}
                csi={csi}
                snapshots={snapshots}
                haGroups={haGroups}
                nodes={nodes}
                rules={rules}
                attempted={attempted.has(step)}
                refusal={checkRefusal(error, checked, { form, cls })}
              />
            )}
            {step === "Add-ons" && (
              <AddOnsStep
                form={form}
                set={set}
                shown={shown}
                cls={cls}
                canTrust={canTrust}
                namespace={namespaceOf(form, namespaces)}
                showAll={attempted.has("Add-ons")}
              />
            )}
            {step === "Policies" && (
              <PoliciesStep
                form={form}
                set={set}
                shown={shown}
                cls={cls}
                canTrust={canTrust}
                namespace={namespaceOf(form, namespaces)}
                advanced={
                  <IdentityStep form={form} set={set} canTrust={canTrust} showAll={attempted.has("Policies")} />
                }
              />
            )}
            {step === "Confirm" && cls && (
              <ConfirmStep
                read={checked.read}
                room={createRoom(form, nodes, usableStorages)}
                backupsWait={backupsWait(form, cls)}
                snapshotsWait={snapshotsWait(form, cls) ? snapshotsWaitText() : undefined}
                onKey={() => {
                  goTo("Add-ons");
                  requestAnimationFrame(() =>
                    wizardRef.current?.querySelector<HTMLElement>("[data-first-key]")?.focus(),
                  );
                }}
                summary={confirmRows}
                onStep={goTo}
              />
            )}

            <ReadError read={{ error: readError, reload: readAgain }} />
            <ErrorBox message={step === "Confirm" ? error : networkRefusal} focus />
            {step === "Confirm" && reasons.length > 0 && <Detail>{reasons.join(" ")}</Detail>}
            {created === undefined ? (
              <div className="actions">
                <button type="button" onClick={() => navigate("/")}>
                  Cancel
                </button>
                <span className="spacer" />
                <BackButton previous={previous} onBack={goTo} />
                {step === "Confirm" ? (
                  <CreateButton
                    blocked={[busy, !checked.accepted, refused].some(Boolean)}
                    block={createBlock}
                    label={createButtonLabel(busy, making, createLabel)}
                    onCreate={() => {
                      void create();
                    }}
                  />
                ) : (
                  <button type="button" className="primary" onClick={next}>
                    Next
                  </button>
                )}
              </div>
            ) : (
              <div className="actions">
                <button
                  type="button"
                  className="primary"
                  onClick={() => navigate(clusterPath(created.namespace, created.name, "options"))}
                >
                  Open cluster
                </button>
              </div>
            )}
          </CopiedFrom.Provider>
        </div>
      </div>
      <DiscardDialog discard={discard} title="Discard new cluster" />
    </section>
  );
}

function BackButton({
  previous,
  onBack,
}: {
  previous: Step | undefined;
  onBack: (step: Step) => void;
}): JSX.Element | null {
  if (previous === undefined) {
    return null;
  }
  return (
    <button type="button" onClick={() => onBack(previous)}>
      Back
    </button>
  );
}
