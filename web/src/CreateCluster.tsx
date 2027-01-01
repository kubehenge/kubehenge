import { useEffect, useEffectEvent, useRef, useState, type JSX, type KeyboardEvent } from "react";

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
  capacityProblems,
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
  nodesNeeded,
  backupsWait,
  snapshotsWait,
  snapshotsWaitText,
  withBackupChoices,
  withBridgeNetwork,
  withProposal,
  proposedBridge,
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
  templateMissing,
  type FieldKey,
  type Form,
  type Step,
} from "./create-form";
import { ConfirmStep, namespaceRefusal, useCreateCheck, useNamespaceCheck } from "./CreateCheck";
import {
  GeneralStep,
  IdentityStep,
  MachinesStep,
  NetworkStep,
  probeAfter,
  useClassTalos,
  useFreeAddresses,
} from "./CreateSteps";
import { DiscardDialog, useDiscardPrompt } from "./Discard";
import { useDatacenterFirewall } from "./Firewall";
import { hasTemplate } from "./FirstCluster";
import { useFleet } from "./fleet";
import { choosable } from "./node-os";
import { offersHA, offersHAGroups, useHARules } from "./Placement";
import { navigate, pushQuery, replaceQuery, useQuery } from "./router";
import { StepBar, type StepState } from "./SetupParts";
import { clusterKey, fromCluster, startable, startKeys, withOfferedVersion } from "./start-from";
import { notCopied } from "./start-from-features";
import { missingReleases } from "./Talos";
import type {
  Block,
  Bridge,
  Cluster,
  ClusterClass,
  ClusterProposal,
  CreateRequest,
  NodeDNS,
  PveNode,
  Storage,
  Versions,
  Session,
} from "./types";
import {
  CopiedFrom,
  Detail,
  ErrorBox,
  ReadError,
  errorMessage,
  filled,
  siteZone,
  siteZoneOf,
  useOpenAtTop,
  usePoll,
} from "./ui";
import { record } from "./values";

// customisationRefusal is the server's error where it names the node customisation, which then shows with it.
const customisationRefusal = (error: string | undefined): string | undefined =>
  error !== undefined && /node customisation|nodeCustomisation/iu.test(error) ? error : undefined;

// checkRefusal is the node customisation's refusal, from a create that failed or from the last check
// of the form as it stands now.
const checkRefusal = (
  error: string | undefined,
  checked: ReturnType<typeof useCreateCheck>,
  of: { form: Parameters<typeof request>[0]; cls: Parameters<typeof request>[1] | undefined },
): string | undefined =>
  customisationRefusal(error ?? (of.cls ? checked.refusalOf(request(of.form, of.cls)) : undefined));

// enterMovesOn is Enter in a field that takes no Enter of its own: not a button, a checkbox, a text
// area, a list that is open, or a dialog's field.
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

// networkRefusalOf is the refusal of the request as it stands now, on the Network step it was made on.
function networkRefusalOf(
  step: Step,
  refusal: { asked: string; message: string } | undefined,
  key: string,
): string | undefined {
  return step === "Network" && refusal?.asked === key ? refusal.message : undefined;
}

// goTo shows a step, which the browser's Back returns from.
const goTo = (s: Step): void => {
  pushQuery("step", s.toLowerCase());
};

// shownStep is the step the address names, where every step before it is complete, as the tabs hold
// to. Otherwise it is the first.
function shownStep(query: string | null, form: Form, cls: ClusterClass | undefined): Step {
  const wanted = steps.find((s) => s.toLowerCase() === query) ?? "General";
  const complete = steps.slice(0, steps.indexOf(wanted)).every((p) => problems(p, form, cls).length === 0);
  return complete ? wanted : "General";
}

// confirmRowsOf is the summary Confirm shows, by the step that sets each row, and in each step split
// into what differs from the defaults and the rest.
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

// withDefaults is the form with the class's own values where the user, or the cluster started from, chose
// one: what the summary is compared with.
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

// Talos is preselected where it can be built: the management cluster runs on it too.
function withTalos(f: Form, classes: ClusterClass[]): Form {
  const c = classes.find((x) => x.distribution === "talos" && hasTemplate(x));
  return c === undefined || f.className !== ""
    ? f
    : withRoom(
        withClass(f, c, () => false),
        c,
      );
}

// versionsKey is where the versions offered are kept: a distribution's, kubeadm's per node OS.
const versionsKey = (distribution: string, nodeOS: string | undefined): string =>
  nodeOS === undefined ? distribution : `${distribution} ${nodeOS}`;

const noNetwork: ReturnType<typeof bridgeNetwork> = {};

// The choices that can ask more of the machines, which then grow to it.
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

// copiedLabels are the labels of the fields whose values a form copies from the cluster it started
// from, by the form key. Those that the cluster left at the wizard's own value are not marked.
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

// copiedFields lists the labels of the copied values that differ from a new form's.
function copiedFields(form: Form): string[] {
  const fresh = newForm();
  // A version no longer offered has its own note.
  return Object.entries(copiedLabels).flatMap(([key, label]) =>
    isCopiedKey(key) &&
    startKeys.has(key) &&
    !(key === "version" && filled(form.versionNote)) &&
    JSON.stringify(form[key]) !== JSON.stringify(fresh[key])
      ? [label]
      : [],
  );
}

function copyGaps(from: Cluster | undefined): { from: string; names: string[] } | undefined {
  return from === undefined ? undefined : { from: from.name, names: notCopied(from) };
}

// copiedContext is what the steps say was copied from the cluster the form started from, if any.
function copiedContext(form: Form, from: Cluster | undefined): { from: string; labels: string[] } | undefined {
  return from === undefined ? undefined : { from: from.name, labels: copiedFields(form) };
}

// isCopiedKey narrows a key of copiedLabels, which Object.entries gives as a string, back to the
// form field it labels.
function isCopiedKey(key: string): key is keyof Form {
  return Object.hasOwn(copiedLabels, key);
}

// createLabelOf is Confirm's create button: it says so when the cluster waits for memory, or when
// its disks may exceed the free space.
function createLabelOf(room: ReturnType<typeof createRoom>): string {
  if (room.nodeWarning !== undefined) {
    return "Create and wait";
  }
  return room.diskWarning === undefined ? "Create" : "Create anyway";
}

// controlPlanesFor is three control planes where the cluster has three online nodes it may use to
// spread them over, unless the user or the cluster started from chose a count.
function controlPlanesFor(entered: Form, nodes: PveNode[], kept: boolean): number {
  if (kept || spreadOver(nodes, entered) < haControlPlanes) {
    return entered.controlPlaneReplicas;
  }
  return haControlPlanes;
}

// createBlockOf is what keeps a cluster of the class from being created now.
// With no class chosen yet, it is the reason every class has, so that the page says so before the first field.
function createBlockOf(cls: ClusterClass | undefined, all: readonly ClusterClass[]): Block | undefined {
  if (cls !== undefined) {
    return blockOf(cls.blocked, "create");
  }
  if (all.every((c) => blockOf(c.blocked, "create") !== undefined)) {
    return blockOf(all[0]?.blocked, "create");
  }
  return undefined;
}

// CreateNotice says before any field why no cluster can be created, and leads to what clears it.
function CreateNotice({ block }: { block: Block | undefined }): JSX.Element | null {
  return block === undefined ? null : (
    <p className="warning">
      <Reason block={block} />
    </p>
  );
}

// CreateButton is Confirm's primary button. It says so when the cluster waits for memory, or when
// its disks exceed the free space of storage that may take them.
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

// stepState marks a step before the current one that is complete as done, and one that Next found
// incomplete as an error.
function stepState(before: boolean, open: boolean, attempted: boolean): StepState {
  if (open) {
    return attempted ? "error" : "todo";
  }
  return before ? "done" : "todo";
}

// useStepsLeft gives the steps that were shown and then left.
function useStepsLeft(step: Step): ReadonlySet<Step> {
  const [left, setLeft] = useState<ReadonlySet<Step>>(new Set());
  useEffect(() => () => setLeft((l) => new Set([...l, step])), [step]);
  return left;
}

// The server checks the name of a new namespace once it is well formed and is not one already managed.
// Create's own refusal of the name holds until the name changes.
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

// useProposal asks for a new cluster's defaults, again when what they follow from changes, and gives
// the bridge the cluster attaches to: the one entered, else the one proposed.
function useProposal(
  entered: Form,
  of: {
    cls: ClusterClass | undefined;
    block: Block | undefined;
    namespaces: string[];
    bridgeOptions: Bridge[];
    talos: ReturnType<typeof useClassTalos>;
    nodeOS: string | undefined;
  },
): {
  proposal: ClusterProposal | undefined;
  bridge: string;
  error: string | undefined;
  reload: () => Promise<void>;
} {
  // A refused create says why above the form.
  const distribution = of.block === undefined ? of.cls?.distribution : undefined;
  const formNamespace = chosenNamespace(entered, of.namespaces);
  const namespace = !entered.newNamespace && of.namespaces.includes(formNamespace) ? formNamespace : "";
  const chosenBridge = entered.bridge;
  // A typed bridge changes with each key, and each question probes hosts.
  const wait = of.bridgeOptions.length === 0 && chosenBridge !== "" ? probeAfter : 0;
  const templates = of.talos?.templates.join(",") ?? "";
  const { nodeOS } = of;
  const [attempt, setAttempt] = useState(0);
  const key = [distribution, chosenBridge, namespace, nodeOS, templates, attempt].join(",");
  const [answer, setAnswer] = useState<{
    key: string;
    distribution: string;
    proposal?: ClusterProposal;
    error?: string;
  }>();
  useEffect(() => {
    let current = true;
    async function ask(d: string): Promise<void> {
      try {
        // The name changes no default, so any valid one asks.
        const proposal = await api.proposeCluster({
          name: "cluster",
          distribution: d,
          bridge: chosenBridge,
          namespace,
          nodeOS,
        });
        if (current) {
          setAnswer({ key, distribution: d, proposal });
        }
      } catch (err) {
        if (current) {
          setAnswer({ key, distribution: d, error: errorMessage(err) });
        }
      }
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    if (distribution !== undefined) {
      timer = setTimeout(() => {
        void ask(distribution);
      }, wait);
    }
    return () => {
      current = false;
      clearTimeout(timer);
    };
  }, [distribution, chosenBridge, namespace, nodeOS, wait, key]);
  // The last answer stays while the next is asked for, so that no field empties in between.
  const last = answer !== undefined && answer.distribution === distribution ? answer : undefined;
  return {
    proposal: last?.proposal,
    bridge: chosenBridge || proposedBridge(last?.proposal),
    error: last?.key === key ? last.error : undefined,
    reload: async () => {
      await Promise.resolve();
      setAttempt((n) => n + 1);
    },
  };
}

const pollTemplates = 15_000;

// useTemplateWait reads the choices again while the form shows one that only a missing VM template holds,
// and gives the Talos releases as last read.
function useTemplateWait(
  form: Form,
  cls: ClusterClass | undefined,
  show: (read: { classes: ClusterClass[]; versions: { os: string; offered: Versions } | undefined }) => void,
): ReturnType<typeof useClassTalos> {
  const first = useClassTalos(cls);
  const [again, setAgain] = useState<typeof first | null>(null);
  const talos = again ?? first;
  const oses = cls?.nodeOSes ?? [];
  const releaseHeld =
    variable(cls, "talosVersion") !== undefined && talos !== undefined && missingReleases(talos).length > 0;
  const held =
    releaseHeld || (oses.length > 0 ? oses.some((o) => choosable(o) && filled(o.noTemplate)) : filled(cls?.noTemplate));
  // Kubeadm's versions on a node OS wait for its template too.
  const waitingOS = filled(templateMissing(form, cls)) ? versionsNodeOS(form, cls) : undefined;
  usePoll(async () => {
    if (!held || cls === undefined) {
      return null;
    }
    const classes = await api.classes();
    const releases = releaseHeld ? await api.talosReleases() : null;
    // Read after the classes, so a template they show as built has its versions too.
    const versions =
      waitingOS === undefined ? undefined : { os: waitingOS, offered: await api.versions(cls.distribution, waitingOS) };
    if (releases !== null) {
      setAgain(releases);
    }
    show({ classes, versions });
    return null;
  }, pollTemplates);
  return talos;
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
  const [targetKeys, setTargetKeys] = useState<Pick<Session, "canUseTargetKeys" | "targetKeys">>({});
  const rules = useHARules();
  const datacenterFirewall = useDatacenterFirewall();
  const wizardStep = useQuery("step");
  const [error, setError] = useState<string>();
  // The error of the last read the wizard builds its steps from, and the reads that failed, to try again.
  const [readError, setReadError] = useState<string>();
  const failedReads = useRef<(() => Promise<void>)[]>([]);
  const readAgain = async (): Promise<void> => {
    const again = failedReads.current;
    failedReads.current = [];
    setReadError(undefined);
    await Promise.all(again.map(async (load) => load()));
  };
  // The server's own words for the credentials that were not stored, behind the error's Detail.
  const [reasons, setReasons] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  // Whether the new namespace is being made, ahead of the cluster.
  const [making, setMaking] = useState(false);
  // The name of a new namespace that Create found refused, with why.
  const [refusedNamespace, setRefusedNamespace] = useState<{ name: string; message: string }>();
  // The cluster created, while the page stays to tell what of the rest failed.
  const [created, setCreated] = useState<Cluster>();
  const [entered, setEntered] = useState<Form>(newForm);
  // A field's problem shows once the field has been changed, or Next was pressed on its step.
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set());
  const [attempted, setAttempted] = useState<ReadonlySet<Step>>(new Set());
  const discard = useDiscardPrompt(touched.size > 0 && created === undefined);
  const cls = classes.find((c) => c.name === entered.className);
  const createBlock = createBlockOf(cls, classes);
  // What the user set, and what the cluster started from set, stays when a default would replace it.
  const kept = (k: keyof Form): boolean => touched.has(k) || (filled(entered.from) && startKeys.has(k));
  // The gateway the free addresses were looked for on before the user typed their own, so that a
  // gateway typed over it moves no address the user left alone.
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
  // Kubeadm offers the versions with a template on the node OS chosen.
  const kubeadmOS = versionsNodeOS(entered, cls);
  const offered = cls ? versionsBy[versionsKey(cls.distribution, kubeadmOS)] : undefined;
  const talos = useTemplateWait(entered, cls, ({ classes: listed, versions }) => {
    setClasses(listed);
    if (versions !== undefined && cls !== undefined) {
      const { os, offered: built } = versions;
      setVersionsBy((all) => ({ ...all, [versionsKey(cls.distribution, os)]: built }));
      // Another class or node OS chosen meanwhile keeps its own version.
      setEntered((f) => (f.className === cls.name && versionsNodeOS(f, cls) === os ? withOfferedVersion(f, built) : f));
    }
  });

  useEffect(() => {
    let current = true;
    const store = (distribution: string, v: Versions): void => {
      if (!current) {
        return;
      }
      setVersionsBy((all) => ({ ...all, [versionsKey(distribution, kubeadmOS)]: v }));
      setEntered((f) => withOfferedVersion(f, v));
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
        setEntered((f) => withTalos(zone === "" ? f : withSiteZone(f, zone), listed));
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
        // The controller refuses a storage another cluster uses in any case. The list only says so sooner.
        setClusters([]);
      }
    }
    async function loadTargetKeys(): Promise<void> {
      try {
        setTargetKeys(await api.session());
      } catch {
        // Unknown counts as not allowed, so the key is typed as without the right.
        setTargetKeys({});
      }
    }
    void loadTargetKeys();
    void loadClasses();
    void loadStorages();
    void loadNodes();
    void loadClusters();
  }, []);

  // Without Sys.Audit on a node Proxmox VE lists none of its bridges, and with nothing listed the
  // bridge is typed in.
  const bridgeOptions = offeredBridges(bridgesByNode, classBridges(cls));
  const usableStorages = offeredStorages(storages, classStorages(cls));
  const proposed = useProposal(entered, {
    cls,
    block: createBlock,
    namespaces,
    bridgeOptions,
    talos,
    nodeOS: kubeadmOS,
  });
  const { bridge } = proposed;
  // A VLAN's network is not the one a node reports on the bridge.
  const { net, network, network6, node } = filled(entered.vlan)
    ? noNetwork
    : bridgeNetwork(bridge, bridgesByNode, dnsByNode);
  // Registering needs a Rancher that one of the clusters runs.
  const rancherExists = clusters.some((x) => record(x.variables["rancher"])["install"] === true);
  const formNamespace = chosenNamespace(entered, namespaces);
  const newNamespaceRefusal = useNewNamespaceRefusal(entered, namespaces, refusedNamespace);
  const filledIn = withProposal(withBridgeNetwork({ ...entered, bridge }, net, kept), proposed.proposal, {
    kept,
    offered,
    perOS: kubeadmOS !== undefined,
    cls,
  });
  const chosen: Form = withBackupChoices(
    {
      ...withTalosRelease(filledIn, talos, offered),
      namespace: formNamespace,
      // A new namespace holds no cluster yet, so no name is in use there.
      taken: clusters
        .filter((x) => x.namespace === formNamespace || (formNamespace === "" && !entered.newNamespace))
        .map((x) => x.name),
      namespaceRefusal: newNamespaceRefusal,
      rancherExists,
      controlPlaneReplicas: controlPlanesFor(entered, nodes, kept("controlPlaneReplicas")),
      mayUseTargetKey: targetKeys.canUseTargetKeys === true,
      targetKeys: targetKeys.targetKeys,
    },
    cls,
    canTrust,
  );
  const probeOn = {
    node,
    bridge,
    vlan: entered.vlan,
    families: entered.families,
    // A gateway the user mistypes must not move the addresses they left alone to its network.
    gateway: gatewayBase ?? chosen.gateway,
    prefix: chosen.prefix,
    gateway6: chosen.gateway6,
    prefix6: chosen.prefix6,
  };
  const free = useFreeAddresses(probeOn, nodesNeeded(chosen), []);
  const typed = useFreeAddresses(probeOn, 0, addressesOf(entered));
  const form = withFreeAddresses(chosen, free, (k) => touched.has(k));
  const haOffered = offersHA(cls, usableStorages, form.storage);
  const snapshots = snapshotsOffer(cls, form.storage);
  const haGroups = offersHAGroups(cls);

  const chooseClass = (name: string): void => {
    const c = classes.find((x) => x.name === name);
    setEntered((f) => withRoom(withClass(f, c, kept), c));
    setTouched((t) => new Set([...t, "class"]));
  };
  // Starting from another cluster, or from none, replaces all but the name and namespace.
  const chooseFrom = (key: string): void => {
    setGatewayBase(undefined);
    const c = clusters.find((x) => clusterKey(x) === key);
    // The versions offered are those of the class chosen now. Another class's are read once it is
    // chosen, and held to then.
    setEntered((f) =>
      c === undefined
        ? withTalos(
            {
              ...withSiteZone(newForm(), f.siteZone),
              name: f.name,
              namespace: f.namespace,
              newNamespace: f.newNamespace,
              typedNamespace: f.typedNamespace,
            },
            classes,
          )
        : withOfferedVersion(
            fromCluster(c, { ...f, cls: classes.find((k) => k.name === c.class) }, siteZone(classes).inEffect),
            c.class === f.className ? offered : undefined,
          ),
    );
    setTouched((t) => new Set(["from", ...[...t].filter((k) => k === "name")]));
  };
  // A cluster's "Clone…" opens the wizard with it in "Start from".
  const asked = useQuery("from");
  const cloned = useRef(false);
  const startFrom = useEffectEvent(chooseFrom);
  useEffect(() => {
    if (!cloned.current && classes.length > 0 && startable(clusters).some((x) => clusterKey(x) === asked)) {
      cloned.current = true;
      startFrom(asked ?? "");
    }
  }, [asked, classes, clusters]);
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
  // React Compiler keeps the context's value while its inputs stay.
  const copied = copiedContext(form, copiedFrom);
  const step = shownStep(wizardStep, form, cls);
  const index = steps.indexOf(step);
  const visited = useStepsLeft(step);
  // A reload shows the first step, as the form is empty, so the address says so too.
  useEffect(() => {
    if (wizardStep !== null && wizardStep !== step.toLowerCase()) {
      replaceQuery("step", step.toLowerCase());
    }
  }, [wizardStep, step]);
  // Confirm leads with what differs from the defaults: what the user set, or copied, and the addresses.
  const confirmRows = confirmRowsOf(
    { form, cls, touched },
    { ha: haOffered, snapshots: snapshots.offered, haGroups, datacenterFirewall },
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
    ...snapshotsProblems(step, form, snapshots),
  };
  const open = Object.values(byField);
  // A cluster that fits the nodes but not what they have free now waits for room.
  const room = createRoom(form, nodes, usableStorages);
  const createLabel = createLabelOf(room);
  const refused = Object.keys(capacityProblems("Machines", form, { nodes, storages: usableStorages })).length > 0;
  const shown = (k: FieldKey): string | undefined => (attempted.has(step) || touched.has(k) ? byField[k] : undefined);
  // The tabs after the first incomplete step are off, and say which step to fill in.
  const wizardRef = useRef<HTMLDivElement>(null);
  const stepsRef = useRef<HTMLElement>(null);
  const stepHeadingRef = useRef<HTMLHeadingElement>(null);
  useOpenAtTop(step, stepsRef, stepHeadingRef);

  // Confirm has the API server check the cluster as it is now, and again when what it holds changes.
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

  // Next on an incomplete step shows every problem of it and puts the cursor on the first.
  const networkRefusal = networkRefusalOf(step, stepRefusal, checkedKey);
  const next = (): void => {
    if (open.length === 0) {
      // What the API server refuses of the network, it says here rather than first on Confirm.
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
      // The namespace field says why, where the name is changed.
      setRefusedNamespace({ name: form.namespace, message: why });
      setAttempted((a) => new Set([...a, "General"]));
      goTo("General");
      requestAnimationFrame(() => wizardRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
      return;
    }
    fleet?.show(c);
    // The access key went with the request.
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
      // The cluster exists: creating it again would fail, so the page offers only the way to it,
      // and the summary says the cluster waits for what was not stored rather than that it is.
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
        <StepBar
          steps={steps}
          navRef={stepsRef}
          states={steps.map((s, i): StepState => {
            if (i === index) {
              return "current";
            }
            const blocked = problems(s, form, cls).length > 0;
            const passed = i < index || visited.has(s);
            const waits = s === "Add-ons" && passed && (backupsWait(form, cls) || snapshotsWait(form, cls));
            return waits && !blocked ? "waits" : stepState(i < index, blocked, attempted.has(s));
          })}
          locked={steps.map((_, i) => i > index && steps.slice(0, i).some((p) => problems(p, form, cls).length > 0))}
          onGo={(i) => goTo(steps[i] ?? step)}
        />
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
                starts={classes.length > 0 ? startable(clusters) : []}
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
                notCopied={copyGaps(clusters.find((x) => clusterKey(x) === form.from))}
                onStep={goTo}
              />
            )}

            <ReadError read={{ error: readError, reload: readAgain }} />
            <ReadError read={{ error: proposed.error, reload: proposed.reload }} />
            {/* A refusal of Create belongs to Confirm. The Machines step shows its own part of it. */}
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

/** BackButton returns to the step before, and is not there on the first. */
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
