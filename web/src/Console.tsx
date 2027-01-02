import { useEffect, useState, type JSX, type ReactNode, type RefObject } from "react";

import { adminPath, adminViews } from "./admin-views";
import {
  clusterActions,
  clusterPath,
  docsHome,
  headlampURL,
  intentPath,
  isEdit,
  views,
  type Intent,
  type View,
} from "./cluster-paths";
import { ApprovalsLink, AwayNotice, FleetRail, clusterLabel, ranked, useFleet, useNotAnswering } from "./fleet";
import {
  Palette,
  ShortcutsDialog,
  upgradeRefused,
  useSearchStart,
  useShortcuts,
  type Command,
  type SearchStart,
  type Shortcut,
} from "./Palette";
import { DockContext, navigate } from "./router";
import { RunsPanel, hasRuns, useCovered, useRuns } from "./Runs";
import { setTheme, themes } from "./theme";
import { TopBar } from "./TopBar";
import type { Cluster, Versions } from "./types";

export interface Here {
  namespace: string;
  name: string;
  view: View;
}

const viewKeys = views.map((v, i) => ({ view: v, key: String(i + 1) }));

const runsKey = "kubehenge-runs";

function useRunsShown(): [boolean, () => void] {
  const [shown, setShown] = useState(() => {
    try {
      return localStorage.getItem(runsKey) === "shown";
    } catch {
      return false;
    }
  });
  const toggle = (): void => {
    const next = !shown;
    setShown(next);
    try {
      localStorage.setItem(runsKey, next ? "shown" : "folded");
    } catch {
      // A browser that keeps nothing still opens and folds the drawer.
    }
  };
  return [shown, toggle];
}

function nextCluster(order: Cluster[], here: Here | undefined, by: number): Cluster | undefined {
  const at = order.findIndex((c) => c.namespace === here?.namespace && c.name === here.name);
  if (at === -1) {
    return by > 0 ? order[0] : order.at(-1);
  }
  return order[(at + by + order.length) % order.length];
}

interface Opens {
  palette: () => void;
  keys: () => void;
  runs: () => void;
  step: (by: number) => void;
}

function shortcutsFor(
  here: Here | undefined,
  may: { canCreate: boolean | undefined; canManage: boolean; down: string | undefined },
  open: Opens,
): Shortcut[] {
  const { canCreate, canManage, down } = may;
  return [
    { keys: "/", what: "Go to or run", run: open.palette },
    { keys: "g c", what: "Clusters", run: () => navigate("/") },
    {
      keys: "g n",
      what: "Create cluster",
      on: canCreate !== false && down === undefined,
      run: () => navigate("/clusters/new"),
    },
    { keys: "g a", what: "Administration", on: canManage, run: () => navigate("/administration") },
    { keys: "[", what: "Previous cluster", run: () => open.step(-1) },
    { keys: "]", what: "Next cluster", run: () => open.step(1) },
    ...viewKeys.map(({ view, key }) => ({
      keys: key,
      what: view.label,
      on: here !== undefined,
      run: () => {
        if (here) {
          navigate(clusterPath(here.namespace, here.name, view.path));
        }
      },
    })),
    { keys: "t r", what: "Show or hide runs", run: open.runs },
    { keys: "?", what: "Keyboard shortcuts", run: open.keys },
  ];
}

function pageCommands(canCreate: boolean | undefined, canManage: boolean, down: string | undefined): Command[] {
  const commands: Command[] = [
    { id: "clusters", label: "Clusters", kind: "Page", keys: "G C", run: () => navigate("/") },
  ];
  if (canCreate !== false) {
    commands.push({
      id: "new",
      label: "Create cluster",
      kind: "Action",
      keys: "G N",
      words: "create new add",
      blocked: down,
      run: () => navigate("/clusters/new"),
    });
  }
  if (canManage) {
    commands.push({
      id: "administration",
      label: "Administration",
      kind: "Page",
      keys: "G A",
      run: () => navigate("/administration"),
    });
    for (const v of adminViews) {
      commands.push({
        id: `administration/${v.path}`,
        label: `Administration: ${v.label}`,
        kind: "Page",
        words: v.words,
        run: () => navigate(adminPath(v.path)),
      });
    }
  }
  return commands;
}

const actionWords: Partial<Record<Intent, string>> = {
  upgrade: "update",
  scale: "resize grow shrink",
  delete: "remove destroy",
  kubeconfig: "credentials access",
  ca: "certificate trust",
  addPool: "worker node group",
  backUp: "backup velero",
  etcdSnapshot: "snapshot etcd",
  restore: "backup recover",
  review: "plan apply staged changes",
};

const actionCommands = (
  c: Cluster,
  label: { id: string; shown: string; settings?: boolean; offered: ReadonlyMap<string, Versions> },
): Command[] => {
  const upgrade = upgradeRefused(c, label.offered);
  return clusterActions(c)
    .filter((a) => label.settings === true || !isEdit(a.intent))
    .map((a) => ({
      id: `${label.id}-${a.intent}`,
      label: `${label.shown}: ${a.label}`,
      kind: "Action",
      blocked: a.blocked?.why ?? (a.intent === "upgrade" ? upgrade : undefined),
      words: isEdit(a.intent) ? "settings options change" : (actionWords[a.intent] ?? ""),
      run: () => navigate(intentPath(c, a.intent)),
    }));
};

function clusterCommands(order: Cluster[], here: Here | undefined, search: SearchStart): Command[] {
  const { offered } = search;
  const opensAt = (c: Cluster): number | undefined => {
    const at = search.opening.indexOf(`${c.namespace}/${c.name}`);
    return at === -1 ? undefined : at;
  };
  const shown = (c: Cluster): string => clusterLabel(c, order);
  const open = order.find((c) => c.namespace === here?.namespace && c.name === here.name);
  const hereViews: Command[] = here
    ? viewKeys.map(({ view, key }) => ({
        id: `here-${view.path}`,
        label: `${here.name}: ${view.label}`,
        kind: "View",
        keys: key,
        run: () => navigate(clusterPath(here.namespace, here.name, view.path)),
      }))
    : [];
  const clusters = order.map((c) => ({
    id: `cluster-${c.namespace}/${c.name}`,
    label: shown(c),
    kind: "Cluster",
    words: `${c.distribution} ${c.version}`,
    opens: opensAt(c),
    run: () => navigate(clusterPath(c.namespace, c.name)),
  }));
  const others = order.filter((c) => c !== open);
  const everyView = others.flatMap((c) =>
    views
      .filter((v) => v.path !== "")
      .map((v) => ({
        id: `view-${c.namespace}/${c.name}/${v.path}`,
        label: `${shown(c)}: ${v.label}`,
        kind: "View",
        run: () => navigate(clusterPath(c.namespace, c.name, v.path)),
      })),
  );
  const hereActions =
    open === undefined ? [] : actionCommands(open, { id: "here-do", shown: shown(open), settings: true, offered });
  const everyAction = others.flatMap((c) =>
    actionCommands(c, { id: `do-${c.namespace}/${c.name}`, shown: shown(c), offered }),
  );
  return [...hereViews, ...hereActions, ...clusters, ...everyView, ...everyAction];
}

function shellClass(settingUp: boolean): string {
  return settingUp ? "shell shell-setup" : "shell";
}

export function Console({
  user,
  headlamp,
  version,
  newer,
  canCreate,
  canManage,
  settingUp,
  path,
  here,
  demo,
  banner,
  main,
  onSignOut,
  children,
}: {
  user: string;
  headlamp: number | undefined;
  version: string | undefined;
  newer: string | undefined;
  canCreate: boolean | undefined;
  canManage: boolean;
  settingUp: boolean;
  path: string;
  here: Here | undefined;
  demo: boolean;
  banner?: ReactNode;
  main: RefObject<HTMLElement | null>;
  onSignOut: () => void;
  children: ReactNode;
}): JSX.Element {
  const fleet = useFleet();
  const down = useNotAnswering();
  const runs = useRuns();
  const anyRuns = hasRuns(runs, fleet);
  const [palette, setPalette] = useState(false);
  const [dock, setDock] = useState<HTMLElement | null>(null);
  const [keys, setKeys] = useState(false);
  const [railAt, setRailAt] = useState<string>();
  const railOpen = railAt === path;
  const [runsShown, toggleRuns] = useRunsShown();
  const stands = fleet?.clusters === undefined ? [] : ranked(fleet.clusters, fleet.health);
  const order = stands.map((r) => r.cluster);
  const search = useSearchStart(stands, here, palette);
  const port = headlamp !== undefined && headlamp > 0 && !settingUp ? headlamp : undefined;

  const open: Opens = {
    palette: () => setPalette(true),
    keys: () => setKeys(true),
    runs: toggleRuns,
    step: (by) => {
      const next = nextCluster(order, here, by);
      if (next) {
        navigate(clusterPath(next.namespace, next.name, here?.view ?? ""));
      }
    },
  };
  const shortcuts = shortcutsFor(here, { canCreate, canManage, down }, open);
  useShortcuts(open.palette, settingUp ? [] : shortcuts);

  const commands: Command[] = [
    ...pageCommands(canCreate, canManage, down),
    ...clusterCommands(order, here, search),
    ...(port === undefined
      ? []
      : [
          {
            id: "headlamp",
            label: "Open Headlamp",
            kind: "Link",
            run: () => window.open(headlampURL(port), "_blank", "noopener"),
          },
        ]),
    ...themes.map((t): Command => ({
      id: `theme-${t.theme}`,
      label: `${t.label} theme`,
      kind: "Action",
      run: () => setTheme(t.theme),
    })),
    ...(anyRuns && !settingUp
      ? [
          {
            id: "runs",
            label: runsShown ? "Hide runs" : "Show runs",
            kind: "Action",
            keys: "T R",
            run: open.runs,
          },
        ]
      : []),
    {
      id: "docs",
      label: "Open documentation",
      kind: "Link",
      words: "docs help guide manual",
      run: () => {
        window.open(docsHome, "_blank", "noopener");
      },
    },
    {
      id: "keys",
      label: "Keyboard shortcuts",
      kind: "Help",
      keys: "?",
      words: "help keys",
      run: open.keys,
    },
    { id: "sign-out", label: "Sign out", kind: "Action", words: "logout log out", run: onSignOut },
    ...search.places,
  ];

  useEffect(() => {
    const close = (): void => setRailAt(undefined);
    const onKey = (e: KeyboardEvent): void => {
      if (e.key === "Escape") {
        close();
      }
    };
    const onPress = (e: PointerEvent): void => {
      if (e.target instanceof Element && e.target.closest(".rail, .rail-toggle") === null) {
        close();
      }
    };
    if (railOpen) {
      document.addEventListener("keydown", onKey);
      document.addEventListener("pointerdown", onPress);
    }
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("pointerdown", onPress);
    };
  }, [railOpen]);

  const runsOpen = !settingUp && anyRuns && runsShown;
  const covered = useCovered(runsOpen);
  return (
    <DockContext value={dock}>
      <div className={`${shellClass(settingUp)}${railOpen ? " shell-rail" : ""}`}>
        <a
          className="skip-link"
          href="#content"
          onClick={(e) => {
            e.preventDefault();
            main.current?.focus();
          }}
        >
          Skip to content
        </a>
        <TopBar
          user={user}
          version={version}
          newer={newer}
          headlamp={port}
          settingUp={settingUp}
          path={path}
          approvals={<ApprovalsLink path={path} />}
          demo={demo}
          runs={runs}
          canManage={canManage}
          anyRuns={anyRuns}
          runsShown={runsShown}
          onPalette={() => open.palette()}
          onRuns={() => open.runs()}
          railOpen={railOpen}
          onRail={() => setRailAt((at) => (at === path ? undefined : path))}
          onSignOut={onSignOut}
        />
        {!settingUp && <FleetRail current={here} canCreate={canCreate} onCreate={() => navigate("/clusters/new")} />}
        <main id="content" className="content" ref={main} tabIndex={-1} inert={covered}>
          {banner}
          <div className="frame">
            <AwayNotice />
            {children}
          </div>
        </main>
        {!settingUp && <div ref={setDock} className="dock" inert={covered} />}
        {runsOpen && <RunsPanel runs={runs} onFold={toggleRuns} />}
        {palette && <Palette commands={commands} onClose={() => setPalette(false)} />}
        {keys && <ShortcutsDialog shortcuts={shortcuts} onClose={() => setKeys(false)} />}
      </div>
    </DockContext>
  );
}
