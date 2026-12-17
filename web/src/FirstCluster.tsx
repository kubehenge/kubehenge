import { useEffect, useState, type JSX } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { useNotAnswering } from "./fleet";
import { Link } from "./router";
import type { ClusterClass } from "./types";
import { Status, distributionName } from "./ui";

const hasTemplate = (c: ClusterClass): boolean =>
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
      } catch {
      }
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
}: {
  canCreate: boolean | undefined;
  canManage: boolean;
}): JSX.Element {
  const classes = useClasses();
  const built = classes === undefined ? undefined : withTemplate(classes);
  const refused = canCreate === false;
  const down = useNotAnswering();
  return (
    <div className="pad first-cluster">
      <dl className="preflight" aria-label="First cluster">
        {built !== undefined && (
          <div>
            <dt>VM template</dt>
            <dd>
              {built.length > 0 ? (
                <Status state="ok" text={built.join(", ")} />
              ) : (
                <>
                  <Status state="warning" text="None yet" />
                  {canManage && <Link to={adminPath("templates")}>Build one</Link>}
                </>
              )}
            </dd>
          </div>
        )}
        {down !== undefined && (
          <div>
            <dt>Management</dt>
            <dd>
              <Status state="warning" text="Not answering" />
              {canManage && <Link to={adminPath("management")}>Details</Link>}
            </dd>
          </div>
        )}
        <div>
          <dt>Rights</dt>
          <dd>
            <Status state={refused ? "warning" : "ok"} text={refused ? "Needs VM.Allocate" : "May create clusters"} />
          </dd>
        </div>
        <div>
          <dt>Clusters</dt>
          <dd>
            <Status state="idle" text="None yet" />
          </dd>
        </div>
      </dl>
      <p className="muted">Seeing a cluster needs VM.Audit on its pool.</p>
    </div>
  );
}
