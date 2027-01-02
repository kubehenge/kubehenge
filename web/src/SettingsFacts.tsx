import { Fragment, useEffect, useState, type JSX, type ReactNode } from "react";

import { blockOf, GateButton, Reason } from "./blocked";
import { boxChanged, boxKeys, BoxFields, usePlan } from "./ManagementPlan";
import { settingFacts, type SettingKey } from "./plan";
import type { SetupStatus } from "./types";
import { Clashed } from "./ui";

const unused = new Set(["None", "GitHub"]);

const fieldless = new Set<SettingKey>(["controllerImage", "extraClusterNamespaces"]);
const addable = new Set(["proxy", "mirrors"]);

export function SettingsFacts({
  status,
  title,
  rows,
  box,
}: {
  status: SetupStatus;
  title: string;
  rows: [string, ReactNode][];
  box: string;
}): JSX.Element | null {
  const planning = usePlan();
  const [asked, setAsked] = useState(() => window.location.hash === `#${box}`);
  useEffect(() => {
    if (window.location.hash === `#${box}`) {
      document.querySelector(`#${box}`)?.scrollIntoView();
    }
  }, [box]);
  const block = status.job?.state === "running" ? undefined : blockOf(status.blocked, "apply");
  const open = rows.length > 0 && planning !== undefined && (asked || boxChanged(planning, box));
  const check = planning?.edit;
  useEffect(() => {
    if (open) {
      check?.(true);
    }
  }, [open, check]);
  if (rows.length === 0) {
    return null;
  }
  if (open) {
    return (
      <div className="box setup-manage" id={box}>
        <h3>{title}</h3>
        {boxKeys(box)
          .filter((k) => fieldless.has(k))
          .map((k) => (
            <Clashed key={k} of={k} name={settingFacts[k].name} />
          ))}
        <BoxFields box={box} planning={planning} />
      </div>
    );
  }
  const empty = addable.has(box) && rows.every(([, value]) => typeof value === "string" && unused.has(value));
  const shown: [string, ReactNode][] = empty ? [[title, "None"]] : rows;
  return (
    <div className="box" id={box}>
      <h3>{title}</h3>
      <div className="summary-head">
        <dl className="summary">
          {shown.map(([name, value]) => (
            <Fragment key={name}>
              <dt>{name}</dt>
              <dd>{value}</dd>
            </Fragment>
          ))}
        </dl>
        <div className="actions">
          <GateButton
            reason={block?.why}
            ariaLabel={`${empty ? "Add" : "Change"} ${title}`}
            onClick={() => setAsked(true)}
          >
            {empty ? "Add" : "Change"}
          </GateButton>
          <Reason block={block} />
        </div>
      </div>
    </div>
  );
}

export function CertificateCheck({ status }: { status: SetupStatus }): JSX.Element {
  const off = status.proxmoxInsecure === true;
  return (
    <div className="box">
      <h3>Connection</h3>
      <dl className="summary">
        <dt>Certificate check</dt>
        <dd>{off ? "Off" : "On"}</dd>
      </dl>
      {off && (
        <>
          <p>To switch it on, run this on the Proxmox VE node, then apply the management cluster again.</p>
          <p>
            <code>sh install.sh --upgrade --proxmox-ca &lt;file&gt;</code>
          </p>
        </>
      )}
    </div>
  );
}
