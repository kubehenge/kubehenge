import { lazy, useEffect, type JSX, type ReactNode } from "react";

import { adminName, adminPath, adminViews, managementEditPath, type AdminView } from "./admin-views";
import { clusterPath, views, type View } from "./cluster-paths";
import { ClusterList } from "./ClusterList";
import { Link, match, usePath } from "./router";
import { ReadError, Skeleton } from "./ui";

const RunPage = lazy(async () => {
  const m = await import("./RunPage");
  return { default: m.RunPage };
});
const ApiTokens = lazy(async () => {
  const m = await import("./ApiTokens");
  return { default: m.ApiTokens };
});
const Administration = lazy(async () => {
  const m = await import("./Administration");
  return { default: m.Administration };
});
const Plugins = lazy(async () => {
  const m = await import("./Plugins");
  return { default: m.Plugins };
});
const Assistants = lazy(async () => {
  const m = await import("./Assistants");
  return { default: m.Assistants };
});
const Consent = lazy(async () => {
  const m = await import("./Consent");
  return { default: m.Consent };
});
const Approvals = lazy(async () => {
  const m = await import("./Approvals");
  return { default: m.Approvals };
});
const Setup = lazy(async () => {
  const m = await import("./Setup");
  return { default: m.Setup };
});
const DashboardOpen = lazy(async () => {
  const m = await import("./DashboardOpen");
  return { default: m.DashboardOpen };
});
const loadClusterDetail = async (): Promise<unknown> => import("./ClusterDetail");
const ClusterDetail = lazy(async () => {
  const m = await import("./ClusterDetail");
  return { default: m.ClusterDetail };
});
const CreateCluster = lazy(async () => {
  const m = await import("./CreateCluster");
  return { default: m.CreateCluster };
});

export type Route =
  | { page: "loading" | "setup" | "forbidden" | "unread" | "create" | "list" | "none" }
  | { page: "administration"; view: AdminView | "" }
  | { page: "cluster"; namespace: string; name: string; view: View }
  | { page: "dashboard"; namespace: string; name: string }
  | { page: "run"; id: string }
  | { page: "plugins" | "tokens" | "assistants" | "consent" | "approvals" };

export interface At {
  route: Route;
  title: string;
  key: string;
}

function adminAt(path: string, canManage: boolean | undefined): At | undefined {
  const admin =
    path === "/administration"
      ? ({ path: "", label: "" } as const)
      : adminViews.find((v) => adminPath(v.path) === (path === managementEditPath ? adminPath("management") : path));
  if (admin === undefined) {
    return undefined;
  }
  const refused: Route = admin.path === "plugins" ? { page: "plugins" } : { page: "forbidden" };
  let route: Route = canManage === true ? { page: "administration", view: admin.path } : refused;
  if (canManage === undefined) {
    route = { page: "unread" };
  }
  return {
    route,
    title: admin.path === "" ? "Administration" : `Administration: ${adminName(admin.path)}`,
    key: "/administration",
  };
}

export function routeAt(path: string, needsSetup: boolean | undefined, canManage: boolean | undefined): At {
  if (needsSetup === undefined) {
    return { route: { page: "loading" }, title: "Kubehenge", key: path };
  }
  if (needsSetup) {
    return { route: { page: "setup" }, title: "Set up", key: path };
  }
  const admin = adminAt(path, canManage);
  if (admin !== undefined) {
    return admin;
  }
  const guess = guessed(path, canManage);
  if (guess !== undefined) {
    return guess;
  }
  if (path === "/assistants") {
    return { route: { page: "assistants" }, title: "Assistants", key: path };
  }
  if (path === "/assistants/consent") {
    return { route: { page: "consent" }, title: "Connect an assistant", key: path };
  }
  if (/^\/approvals(?:\/[^/]+)?$/u.test(path)) {
    return { route: { page: "approvals" }, title: "Approvals", key: path };
  }
  if (path === "/clusters/new") {
    return { route: { page: "create" }, title: "Create cluster", key: path };
  }
  const detail = match("/clusters/:namespace/:name", path) ?? match("/clusters/:namespace/:name/:view", path);
  const view = views.find((v) => v.path === (detail?.["view"] ?? ""));
  const namespace = detail?.["namespace"];
  const name = detail?.["name"];
  if (view && namespace !== undefined && name !== undefined) {
    return {
      route: { page: "cluster", namespace, name, view: view.path },
      title: view.path ? `${name}: ${view.label}` : name,
      key: clusterPath(namespace, name),
    };
  }
  if (path === "/" || path === "/clusters") {
    return { route: { page: "list" }, title: "Clusters", key: "/" };
  }
  if (path.startsWith("/runs/") && path.length > "/runs/".length) {
    return { route: { page: "run", id: path.slice("/runs/".length) }, title: "Run", key: path };
  }
  return { route: { page: "none" }, title: notFound, key: path };
}

function dashboardAt(path: string): At | undefined {
  const found = match("/clusters/:namespace/:name/dashboard", path);
  const namespace = found?.["namespace"];
  const name = found?.["name"];
  return namespace !== undefined && name !== undefined
    ? { route: { page: "dashboard", namespace, name }, title: `${name}: dashboard`, key: path }
    : undefined;
}

function guessed(path: string, canManage: boolean | undefined): At | undefined {
  if (path === "/tokens") {
    return { route: { page: "tokens" }, title: "API tokens", key: path };
  }
  if (["/setup", "/login", "/signin", "/home", "/dashboard"].includes(path)) {
    return { route: { page: "list" }, title: "Clusters", key: "/" };
  }
  if (path.startsWith("/administration/")) {
    return {
      route: canManage === true ? { page: "administration", view: "" } : { page: "forbidden" },
      title: "Administration",
      key: "/administration",
    };
  }
  return dashboardAt(path);
}

export function RoutePage({
  route,
  canCreate,
  canManage,
  canTrust,
  namespaces,
  headlamp,
  onSetupChanged,
  setupRead,
}: {
  route: Route;
  canCreate: boolean | undefined;
  canManage: boolean;
  canTrust: boolean | undefined;
  namespaces: string[];
  headlamp: number | undefined;
  onSetupChanged: () => void;
  setupRead: { error: string | undefined; next: () => number; reload: () => Promise<void> };
}): JSX.Element {
  useEffect(() => {
    void loadClusterDetail();
  }, []);
  switch (route.page) {
    case "loading": {
      return <Skeleton rows={6} />;
    }
    case "setup": {
      return <Setup onReady={onSetupChanged} />;
    }
    case "administration": {
      return <Administration view={route.view} onSetupChanged={onSetupChanged} />;
    }
    case "unread": {
      return (
        <section className="panel">
          <div className="toolbar">
            <h2>Administration</h2>
          </div>
          <ReadError read={setupRead} />
          {setupRead.error === undefined && <Skeleton rows={6} />}
        </section>
      );
    }
    case "forbidden": {
      return (
        <NoPage title="Administrators only">
          Needs the Administrator role on the root path <code>/</code> in Proxmox VE.
        </NoPage>
      );
    }
    case "create": {
      return <CreateCluster canTrust={canTrust} namespaces={namespaces} />;
    }
    case "cluster": {
      return (
        <ClusterDetail
          namespace={route.namespace}
          name={route.name}
          view={route.view}
          headlamp={headlamp}
          canCreate={canCreate}
        />
      );
    }
    case "dashboard": {
      return <DashboardOpen namespace={route.namespace} name={route.name} />;
    }
    case "list": {
      return <ClusterList canCreate={canCreate} canManage={canManage} />;
    }
    case "run": {
      return <RunPage id={route.id} />;
    }
    case "plugins": {
      return (
        <section className="page">
          <div className="page-head">
            <div className="page-title">
              <h2>Plugins</h2>
            </div>
          </div>
          <section className="panel">
            <Plugins />
          </section>
        </section>
      );
    }
    case "tokens": {
      return <ApiTokens />;
    }
    case "assistants": {
      return <Assistants />;
    }
    case "consent": {
      return <Consent />;
    }
    case "approvals": {
      return <Approvals />;
    }
    case "none": {
      break;
    }
  }
  return <NoPage />;
}

const notFound = "Page not found";

function NoPage({ title = notFound, children }: { title?: string; children?: ReactNode }): JSX.Element {
  const path = usePath();
  return (
    <section className="panel no-page">
      <h2>{title}</h2>
      <p>
        {children ?? (
          <>
            Nothing at <code>{path}</code>.
          </>
        )}
      </p>
      <Link className="button primary" to="/">
        Go to clusters
      </Link>
    </section>
  );
}
