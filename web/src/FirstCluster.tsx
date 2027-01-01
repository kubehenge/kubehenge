import { useEffect, useState, type JSX, type ReactNode } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { CreateButton, useNotAnswering } from "./fleet";
import { Link } from "./router";
import type { ClusterClass } from "./types";
import { distributionName } from "./ui";

export const hasTemplate = (c: ClusterClass): boolean =>
  (c.nodeOSes ?? []).length > 0
    ? (c.nodeOSes ?? []).some((o) => o.noTemplate === undefined)
    : c.noTemplate === undefined;

export const withTemplate = (classes: ClusterClass[]): string[] =>
  classes.filter((c) => hasTemplate(c)).map((c) => distributionName(c.distribution));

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
      } catch {}
    }
    void load();
    return () => {
      current = false;
    };
  }, []);
  return classes;
}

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
