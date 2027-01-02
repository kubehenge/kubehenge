import { useEffect, useState, type JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { Link } from "./router";
import { Copy, ErrorBox, Skeleton, errorMessage } from "./ui";

const localPort = /(?<port>\d+):\d+$/u;

export function DashboardOpen({ namespace, name }: { namespace: string; name: string }): JSX.Element {
  const [command, setCommand] = useState<string>();
  const [error, setError] = useState<string>();

  useEffect(() => {
    const open = async (): Promise<void> => {
      try {
        const opened = await api.openDashboard(namespace, name);
        if (opened.url === undefined) {
          setCommand(opened.command);
        } else {
          window.location.replace(opened.url);
        }
      } catch (err) {
        setError(errorMessage(err));
      }
    };
    void open();
  }, [namespace, name]);

  return (
    <section className="page">
      <div className="page-head">
        <h2>Dashboard</h2>
      </div>
      {command === undefined && error === undefined && <Skeleton rows={2} />}
      {command !== undefined && (
        <>
          <p>Forward a port to open it</p>
          <code className="command">{command}</code>
          <p>
            <Copy text={command} label="Copy command" />
          </p>
          <p>Then open http://localhost:{localPort.exec(command)?.groups?.["port"]}</p>
        </>
      )}
      <ErrorBox message={error} />
      <p>
        <Link to={clusterPath(namespace, name)}>Back to cluster</Link>
      </p>
    </section>
  );
}
