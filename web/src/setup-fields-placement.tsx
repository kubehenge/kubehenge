import { useContext, type JSX } from "react";

import { MemberNodes } from "./MemberNodes";
import { unreachable, unreachableProblem } from "./offline-nodes";
import { nodeFault, nodeNote } from "./Placement";
import type { SetupDraft } from "./setup-draft";
import { FieldError, advancedProblem } from "./setup-fields-common";
import { unreachableNode, firstSentence } from "./setup-form";
import { SetupAdvanced } from "./SetupParts";
import type { SetupFindings } from "./types";
import { Choice, Field, Said, Faults, Clashed, Clashing } from "./ui";

const nodeFaultsOf = (stepped: boolean, findings: SetupFindings | undefined): Record<string, string> =>
  stepped ? {} : nodeFaultsIn(findings);

const nodeFaultsIn = (findings: SetupFindings | undefined): Record<string, string> =>
  Object.fromEntries(
    (findings?.errors ?? []).flatMap((e) => {
      const node = unreachableNode.exec(e)?.groups?.["node"];
      return node === undefined ? [] : [[node, e]];
    }),
  );

const nodeCure = (text: string): string => text.slice(firstSentence(text).length).trim() || text;

const lacksContent = /lacks the (?<content>\S+) content type/u;

function storageFaultsOf(findings: SetupFindings | undefined, name: string, content: string): string | undefined {
  const faults =
    findings?.errors.filter(
      (e) => e.startsWith(`Storage ${name} `) && (lacksContent.exec(e)?.groups?.["content"] ?? content) === content,
    ) ?? [];
  return faults.length > 0 ? faults.join("\n") : undefined;
}

const sharedNodes = /^\d+ management VMs? share /u;

const sharedNodesOf = (findings: SetupFindings | undefined): string[] =>
  findings?.warnings.filter((w) => sharedNodes.test(w)) ?? [];

export function PlacementFields({ draft, advancedOpen }: { draft: SetupDraft; advancedOpen: boolean }): JSX.Element {
  const { form, effective, set, shown, nodes, fixed, offers, missing, findings } = draft;
  const members = draft.status.managementMembers ?? [];
  const clashes = useContext(Clashing);
  const nodeFaults = nodeFaultsOf(!draft.manage, findings);
  const storageFaults = {
    vmDatastore: storageFaultsOf(findings, effective.vmDatastore, "images"),
    imageDatastore: storageFaultsOf(findings, effective.imageDatastore, "import"),
    bootstrapDatastore: storageFaultsOf(findings, effective.bootstrapDatastore, "iso"),
  };
  return (
    <>
      {members.length > 0 ? (
        <MemberNodes
          members={members}
          chosen={form.nodes}
          options={nodes.map((n) => ({ node: n.node, label: `${n.node}${nodeNote(n)}`, online: n.online }))}
          onChange={(chosen) => set("nodes", chosen)}
        >
          {Object.entries(nodeFaults).map(([node, fault]) => (
            <p key={node} className="field-error" role="alert">
              <Said text={`${node}: ${nodeCure(fault)}`} />
            </p>
          ))}
          <FieldError message={shown("nodes")} />
        </MemberNodes>
      ) : (
        <fieldset className="group node-row">
          <legend>Proxmox VE nodes</legend>
          {nodes.map((n) => (
            <div key={n.node}>
              <label className="check" title={nodeFault(n.node, n.fault)}>
                <input
                  type="checkbox"
                  disabled={!n.online && !form.nodes.includes(n.node)}
                  checked={form.nodes.includes(n.node)}
                  onChange={(e) =>
                    set("nodes", e.target.checked ? [...form.nodes, n.node] : form.nodes.filter((x) => x !== n.node))
                  }
                />{" "}
                {n.node}
                {!n.online && nodeFaults[n.node] === undefined && <span className="muted">{nodeNote(n)}</span>}
              </label>
              {nodeFaults[n.node] !== undefined && (
                <p className="field-error" role="alert">
                  <Said text={`${n.node}: ${nodeCure(nodeFaults[n.node] ?? "")}`} />
                </p>
              )}
            </div>
          ))}
          <FieldError message={shown("nodes")} />
        </fieldset>
      )}
      <Clashed of="nodes" />
      <Faults
        label="Node faults"
        problems={nodes
          .filter((n) => unreachable(n) && nodeFaults[n.node] === undefined)
          .map((n) => unreachableProblem(n.node, n.fault ?? ""))}
      />
      {sharedNodesOf(findings).map((w) => (
        <output key={w} className="field-warning">
          {w}
        </output>
      ))}
      <Field label="VM disks" error={shown("vmDatastore") ?? storageFaults.vmDatastore}>
        {(id) =>
          fixed ? (
            <input id={id} readOnly value={fixed.vmDatastore} />
          ) : (
            <Choice
              id={id}
              value={effective.vmDatastore}
              options={offers.vmDisks}
              onChoose={(v) => set("vmDatastore", v)}
            />
          )
        }
      </Field>
      <Clashed of="vmDatastore" />
      <SetupAdvanced
        open={
          advancedOpen ||
          clashes.has("imageDatastore") ||
          clashes.has("bootstrapDatastore") ||
          advancedProblem(shown, "Placement") ||
          missing.images !== undefined ||
          missing.isos !== undefined ||
          storageFaults.imageDatastore !== undefined ||
          storageFaults.bootstrapDatastore !== undefined
        }
        title="Images"
        note="Talos image, cloud-init images"
      >
        <Field label="Talos image" error={missing.images ?? shown("imageDatastore") ?? storageFaults.imageDatastore}>
          {(id) => (
            <Choice
              id={id}
              value={effective.imageDatastore}
              options={offers.images}
              onChoose={(v) => set("imageDatastore", v)}
            />
          )}
        </Field>
        <Clashed of="imageDatastore" />
        <Field
          label="Cloud-init images"
          error={missing.isos ?? shown("bootstrapDatastore") ?? storageFaults.bootstrapDatastore}
        >
          {(id) => (
            <Choice
              id={id}
              value={effective.bootstrapDatastore}
              options={offers.isos}
              onChoose={(v) => set("bootstrapDatastore", v)}
            />
          )}
        </Field>
        <Clashed of="bootstrapDatastore" />
      </SetupAdvanced>
    </>
  );
}
