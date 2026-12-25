import { useEffect, useState, type JSX, type ReactNode } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { CreateButton, useNotAnswering } from "./fleet";
import { Link } from "./router";
import type { ClusterClass } from "./types";
import { distributionName } from "./ui";

/** hasTemplate is whether a class has a VM template to build clusters from, on at least one node OS. */
export const hasTemplate = (c: ClusterClass): boolean =>
  (c.nodeOSes ?? []).length > 0
    ? (c.nodeOSes ?? []).some((o) => o.noTemplate === undefined)
    : c.noTemplate === undefined;

/** withTemplate are the distributions with a VM template to build clusters from. */
export const withTemplate = (classes: ClusterClass[]): string[] =>
  classes.filter((c) => hasTemplate(c)).map((c) => distributionName(c.distribution));

// The checks read the classes once. Undefined until then, and on failure, where the row stays out.
function useClasses(): ClusterClass[] | undefined {
  const [classes, setClasses] = useState<ClusterClass[]>();
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const listed = await api.classes();
        if (current) {
          setClasses(listed);
        }
      } catch {
        // Creating says what is wrong with the classes in any case.
      }
    }
    void load();
    return () => {
      current = false;
    };
  }, []);
  return classes;
}

/** FirstCluster is the fleet list while there is no cluster: the next step, and the button for it. */
export function FirstCluster({
  canCreate,
  canManage,
  createNeeds,
}: {
  canCreate: boolean | undefined;
  canManage: boolean;
  createNeeds: string;
}): JSX.Element {
  const classes = useClasses();
  const refused = canCreate === false;
  const down = useNotAnswering();
  const unbuilt = classes !== undefined && withTemplate(classes).length === 0;
  const step = (): ReactNode => {
    if (down !== undefined && canManage) {
      return <Link to={adminPath("management")}>Management cluster</Link>;
    }
    if (refused) {
      return createNeeds;
    }
    if (unbuilt) {
      return <>Build a VM template first. {canManage && <Link to={adminPath("templates")}>Build one</Link>}</>;
    }
    return "No clusters in your pools.";
  };
  return (
    <div className="pad first-cluster">
      <p>{step()}</p>
      <CreateButton refused={refused} title={refused ? createNeeds : undefined} />
    </div>
  );
}
