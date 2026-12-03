import { useEffect, useRef, type JSX } from "react";

import { sharedKeyAnchor } from "./admin-views";
import { backupKeys } from "./Backups";
import { CredentialField } from "./CredentialField";

/** SharedBackupKey is the key every cluster's etcd snapshots are written with. A link to it lands here. */
export function SharedBackupKey(): JSX.Element {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (window.location.hash === `#${sharedKeyAnchor}`) {
      box.current?.scrollIntoView({ block: "center" });
      box.current?.querySelector("input")?.focus();
    }
  }, []);
  return (
    <div className="box" id={sharedKeyAnchor} ref={box}>
      <CredentialField
        label="Cluster backup key"
        purpose="backup"
        keys={backupKeys}
        hint="S3 key for the clusters' etcd snapshots. Not the one above."
      />
    </div>
  );
}
