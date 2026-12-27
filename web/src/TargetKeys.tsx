import { useEffect, useRef, type JSX } from "react";

import { targetKeyAnchor } from "./admin-views";
import { backupKeys } from "./Backups";
import { CredentialField } from "./CredentialField";

/** TargetKeys holds the key of each backup target. A link to it lands here. */
export function TargetKeys({ targets }: { targets: string[] }): JSX.Element {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (window.location.hash === `#${targetKeyAnchor}`) {
      box.current?.scrollIntoView({ block: "center" });
    }
  }, []);
  return (
    <div className="box" id={targetKeyAnchor} ref={box}>
      <h3>Target keys</h3>
      {targets.map((t) => (
        <CredentialField
          key={t}
          label={`Key for ${t}`}
          setLabel="Set key"
          purpose="backup"
          target={t}
          keys={backupKeys}
          hint="Clusters with backups on can read it"
        />
      ))}
    </div>
  );
}
