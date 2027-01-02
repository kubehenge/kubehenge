import { useState, type JSX } from "react";

import { api } from "./api";
import { Submit } from "./blocked";
import { certificateCause, nodeCommand, silentWord } from "./offline-nodes";
import { usePlace } from "./place";
import type { Cluster, ClusterClass, HARule, HARules, PveNode, Storage } from "./types";
import {
  Detail,
  Dialog,
  ErrorBox,
  Field,
  Info,
  ReadError,
  Status,
  filled,
  stageLabel,
  useChange,
  useClasses,
  useOnce,
  type Once,
} from "./ui";
import { flag, record, texts } from "./values";

export const placements = ["any", "rule", "nodes"] as const;
export type Placement = (typeof placements)[number];

export interface Place {
  placement: Placement;
  haRule: string;
  nodes: string[];
}

export const anyNode: Place = { placement: "any", haRule: "", nodes: [] };

export const placeOf = (allowed: string[] | undefined): Place =>
  allowed === undefined || allowed.length === 0 ? anyNode : { placement: "nodes", haRule: "", nodes: allowed };

export const allowedNodes = (p: Place): string[] | undefined => (p.placement === "any" ? undefined : p.nodes);

export function placeText(p: Place): string {
  const byPlacement: Record<Placement, string> = {
    any: "Any node",
    rule: `HA rule ${p.haRule}: ${p.nodes.join(", ")}`,
    nodes: p.nodes.join(", "),
  };
  return byPlacement[p.placement];
}

export function placeProblem(p: Place): string | undefined {
  if (p.placement === "rule" && !p.haRule) {
    return "Choose an HA rule";
  }
  if (p.placement === "nodes" && p.nodes.length === 0) {
    return "Choose at least one node";
  }
  return undefined;
}

export interface HARulesRead {
  haRules: HARules | undefined;
  haRulesError: string | undefined;
  reload?: () => Promise<void>;
}

export function useHARules(): HARulesRead {
  const at = usePlace();
  const { data, error, reload } = useOnce(async () => api.haRules(at));
  return { haRules: data, haRulesError: error, reload };
}

const ruleLabel = (r: HARule): string =>
  `${r.rule}${filled(r.comment) ? ` (${r.comment})` : ""}: ${r.allowed.join(", ")}${r.strict === true ? ", strict" : ""}`;

function rulesHint({ haRules, haRulesError, reload }: HARulesRead): JSX.Element | undefined {
  if (filled(haRulesError)) {
    return (
      <>
        Couldn&apos;t read the HA rules
        <Detail>{haRulesError}</Detail>
        {reload !== undefined && (
          <button
            type="button"
            onClick={() => {
              void reload();
            }}
          >
            Try now
          </button>
        )}
      </>
    );
  }
  if (haRules && !haRules.readable) {
    return <>Reading HA rules needs Sys.Audit on /</>;
  }
  if (haRules?.rules.length === 0) {
    return <>No enabled HA node-affinity rules</>;
  }
  return undefined;
}

const noNodes: string[] = [];

const noPveNodes: PveNode[] = [];

export const nodeNote = (n: PveNode): string => {
  if (n.online) {
    return "";
  }
  return filled(n.fault) ? ` (${silentWord(n.fault)})` : " (offline)";
};

export const nodeAdvice = (node: string, reason: string): string =>
  certificateCause(reason) ? `Run ${nodeCommand} on ${node}.` : `Check that ${node} answers the other nodes.`;

export const nodeFault = (node: string, reason: string | undefined): string | undefined =>
  filled(reason) ? `${reason}. ${nodeAdvice(node, reason)}` : undefined;

function choices(nodes: PveNode[], kept: string[]): { node: string; note: string; why?: string; down?: boolean }[] {
  const seen = nodes.map((n) => ({
    node: n.node,
    note: nodeNote(n),
    why: nodeFault(n.node, n.fault),
    down: !n.online,
  }));
  const unseen = kept
    .filter((x) => !nodes.some((n) => n.node === x))
    .map((node) => ({ node, note: " (not shown to you)" }));
  return [...seen, ...unseen];
}

export function PlacementFields({
  value,
  onChange,
  problem,
  hint,
  warning,
  nodes,
  kept = noNodes,
  rules: read,
  framed = true,
}: {
  value: Place;
  onChange: (p: Place) => void;
  problem: string | undefined;
  hint?: string | undefined;
  warning?: string | undefined;
  nodes: PveNode[];
  kept?: string[] | undefined;
  rules: HARulesRead;
  framed?: boolean;
}): JSX.Element {
  const rules = read.haRules?.rules ?? [];
  const nodesOf = (rule: string): string[] => rules.find((r) => r.rule === rule)?.allowed ?? [];
  const choose = (placement: Placement): void => {
    const chosen: Record<Placement, string[]> = { any: [], rule: nodesOf(value.haRule), nodes: value.nodes };
    onChange({ ...value, placement, nodes: chosen[placement] });
  };
  const rulesNote = rulesHint(read);
  const [touched, setTouched] = useState(false);
  const shownProblem = touched ? problem : undefined;
  return (
    <fieldset
      className={framed ? "group" : "bare"}
      aria-label={framed ? undefined : "Placement"}
      aria-describedby={hint === undefined ? undefined : "placement-hint"}
    >
      {framed && <legend>Placement</legend>}
      {warning !== undefined && (
        <p className="hint">
          <Status state="warning" text={warning} />
        </p>
      )}
      {hint !== undefined && (
        <p className="hint" id="placement-hint">
          {hint}
        </p>
      )}
      <label className="check">
        <input type="radio" name="placement" checked={value.placement === "any"} onChange={() => choose("any")} /> Any
        node
      </label>
      <label className="check">
        <input
          type="radio"
          name="placement"
          checked={value.placement === "rule"}
          disabled={rules.length === 0}
          onChange={() => choose("rule")}
        />{" "}
        HA rule nodes
      </label>
      {value.placement === "rule" && (
        <Field label="HA rule" error={shownProblem}>
          {(id) => (
            <select
              id={id}
              value={value.haRule}
              onChange={(e) => {
                setTouched(true);
                onChange({ ...value, haRule: e.target.value, nodes: nodesOf(e.target.value) });
              }}
            >
              <option value="" disabled>
                Choose…
              </option>
              {rules.map((r) => (
                <option key={r.rule} value={r.rule}>
                  {ruleLabel(r)}
                </option>
              ))}
            </select>
          )}
        </Field>
      )}
      {rulesNote !== undefined && <div className="hint">{rulesNote}</div>}
      <label className="check">
        <input type="radio" name="placement" checked={value.placement === "nodes"} onChange={() => choose("nodes")} />{" "}
        Chosen nodes
      </label>
      {value.placement === "nodes" && (
        <fieldset className="group">
          <legend>Nodes</legend>
          {choices(nodes, kept).map(({ node, note, why, down }) => (
            <label key={node} className="check" title={why}>
              <input
                type="checkbox"
                aria-invalid={shownProblem === undefined ? undefined : true}
                checked={value.nodes.includes(node)}
                disabled={down === true && !value.nodes.includes(node)}
                onChange={(e) => {
                  setTouched(true);
                  onChange({
                    ...value,
                    nodes: e.target.checked ? [...value.nodes, node] : value.nodes.filter((x) => x !== node),
                  });
                }}
              />{" "}
              {node}
              {note}
            </label>
          ))}
          {problem !== undefined &&
            (touched ? (
              <p className="field-error" role="alert">
                {problem}
              </p>
            ) : (
              <p className="hint">{problem}</p>
            ))}
        </fieldset>
      )}
    </fieldset>
  );
}

export const haAnnotation = "kubehenge.dev/proxmox-ha";

export function offersHA(c: ClusterClass | undefined, storages: Storage[], storage: string | undefined): boolean {
  return (
    c?.annotations?.[haAnnotation] === "true" &&
    c.variables.some((v) => v.name === "proxmoxHA") &&
    storages.some((s) => s.storage === storage && s.shared)
  );
}

export interface HAOffer {
  offered: boolean;
  unread?: Once<unknown>;
}

export function useHAOffered(className: string, storage: string | undefined): HAOffer {
  const at = usePlace();
  const storages = useOnce(async () => api.storages(at));
  const cls = useClasses().data?.find((c) => c.name === className);
  const offers = cls?.annotations?.[haAnnotation] === "true" && cls.variables.some((v) => v.name === "proxmoxHA");
  if (offers && storages.data === undefined) {
    return { offered: false, unread: storages };
  }
  return { offered: offersHA(cls, storages.data ?? [], storage) };
}

export const haText = (on: boolean): string => (on ? "On" : "Off");

export function HAField({ checked, onChange }: { checked: boolean; onChange: (on: boolean) => void }): JSX.Element {
  return (
    <>
      <label className="check">
        <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} /> Use Proxmox VE HA
      </label>
      <Info about="Proxmox VE HA">
        Keeps control-plane VMs on separate nodes and restarts them elsewhere when a node fails. Nodes running HA VMs
        reboot if they lose quorum.
      </Info>
    </>
  );
}

export const haOn = (c: Cluster): boolean => flag(c.variables["proxmoxHA"]) !== false;

export function PlacementDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const kept = texts(c.variables["allowedNodes"]);
  const initial = placeOf(kept);
  const [value, setValue] = useState(initial);
  const at = usePlace();
  const nodesRead = useOnce(async () => api.nodes(at));
  const nodes = nodesRead.data ?? noPveNodes;
  const rules = useHARules();
  const { busy, error, send } = useChange(c, onClose);
  const problem = placeProblem(value);
  const next = allowedNodes(value) ?? null;
  const changed = JSON.stringify(next) !== JSON.stringify(allowedNodes(initial) ?? null);
  return (
    <Dialog
      title="Edit placement"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { allowedNodes: next } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={problem} told={value.placement === "nodes"}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <PlacementFields
        value={value}
        onChange={setValue}
        problem={problem}
        hint="Applies to new VMs"
        nodes={nodes}
        kept={kept}
        rules={rules}
        framed={false}
      />
      <ReadError read={nodesRead} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

export const sysAuditAnnotation = "kubehenge.dev/sys-audit";

export const offersHAGroups = (cls: ClusterClass | undefined): boolean =>
  cls?.annotations?.[sysAuditAnnotation] === "true" && cls.variables.some((v) => v.name === "ccm");

export const managementEndpointAnnotation = "kubehenge.dev/management-endpoint";

export function useAutoscalerInCluster(c: Cluster): boolean {
  const { data } = useClasses();
  return data?.find((x) => x.name === c.class)?.annotations?.[managementEndpointAnnotation] === "true";
}

export const haGroupsOn = (c: Cluster): boolean => flag(record(c.variables["ccm"])["haGroups"]) === true;

export function HAGroupsField({
  checked,
  onChange,
}: {
  checked: boolean;
  onChange: (on: boolean) => void;
}): JSX.Element {
  return (
    <>
      <label className="check">
        <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} /> Add HA rule labels
      </label>
      <Info about="HA rule labels">
        Lets workloads spread across the nodes&apos; HA groups. The token gets Sys.Audit on / to read the cluster
        configuration.
      </Info>
    </>
  );
}

export function useHAGroupsOffered(c: Cluster): boolean {
  return offersHAGroups(useClasses().data?.find((x) => x.name === c.class));
}
