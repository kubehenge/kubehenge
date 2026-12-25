# Interface design

The shared pieces every page builds on. Words follow WRITING.md. Colours, spacing and type come from the custom properties at the top of `src/styles.css`.

## Shell

- The top bar holds the brand, the two areas, the management cluster's state (`ManagementMark`, a link to its page), the palette, the runs toggle and the account.
- Below it, the fleet rail is on the left and the page on the right. Only first-run setup has no rail.
- Runs are a small menu under the top bar's Running button, folded at first. The button, the menu's own fold button and the palette (Show runs, T R) toggle it. Escape, a press elsewhere or following a run folds it. The choice is kept in `localStorage` under `kubehenge-runs`.
- A long run is shown where the user is, never only in its log. The Running button names the run under way with its phase and a clock. The page the run belongs to shows `RunsProgress`. A cluster page shows one line per run (steps done and the current step, the first error pinned, `Open run` one click further), so its own content comes first. An Administration page shows the steps. A run that reports no steps gets them server-side, in one place (`jobRun`, from the stages the appliance reads off the log).

- The keyboard: a skip link is the first stop, a closed dialog gives the focus back to its opener or, when that is gone, to the content, menus walk with the arrow keys and close when focus leaves, and guessable addresses (`/login`, `/setup`, an unknown Administration page) lead to their page.

## Content width

`.frame` is the one centred column. `--page-width` (100rem) is its maximum, the same on every page and tab, and the shell wraps every page in it. A page never sets its own maximum width. Tables inside it cap their columns and give spare width to columns that carry facts.

## Options list

A cluster's Options tab is a filter and a list of option groups beside one table. Each row is the option, then what it is set to. A setting with two states shows a switch before its value, with no On or Off words. Every editor is a dialog. A setting that needs input opens its dialog when switched on, and stages at once with Undo when switched off. The switch stands on while that dialog is open. A setting that is blocked shows its switch disabled with the reason as its title, before any form. Edit follows the value, and "Planned" sits under it. A row carries an `Info` only where its label does not explain itself. Review plan shows the changes first, then the checks, with the box to accept them beside Apply. A dialog says what its change does to the nodes in one line above its buttons (`consequence` on `Dialog`). Pages with the side rail are up to 140rem wide so tables use a wide screen. Forms keep a readable measure, the create wizard's card is no wider than its widest step, and the demo banner spans the page.

## Card

`.panel` is the card: a bordered, rounded surface on `--panel`. Stack panels with the default gap. A page of fields closes in one panel.

## Section heading

`.toolbar h2` heads a panel, with its actions at the end of the row. A group inside a panel uses `.section-head h3`. Headings are nouns of at most four words.

## Action menu

`RowMenu` (`ui.tsx`) is a popover menu. Without `text` its toggle is the dots icon, for a table row. With `text` it is a labelled button with a chevron, for a page header. `MenuGroup` heads a run of items (Change, Download, Open). A destructive item sits last, after a rule, in the danger colour.

## Page header

A cluster's header is one row at 1440 and wider. It has at most one primary action (Upgrade, or Resume when paused), at most two neutral ones (Scale, Kubeconfig) and one More menu for the rest. An action that acts at once asks first, or says in its dialog that it acts at once (Pause). Every action in the header is also in the palette, from `clusterActions` in `cluster-paths.ts`.

## Fleet

The list shows what a row shows: the filter matches the name, the state words and the Proxmox VE hosts the row displays, so a match is always visible. The Hosts column shows three hosts and a "+N" button that opens the rest, matching hosts first, so typing a failed node's name lists every cluster on it. Paused is a state badge in the status cell. The fleet rail shows on every page, the Clusters page included. Under 900px it is a drawer opened from the top bar, and the account controls fold into their menu under 1100px. Beside the rail the fleet table drops the endpoint below 1300px, folds the distribution under the version below 1200px and turns each row into a card below 900px, so nothing clips from 1024 up. Faults that hit the whole fleet, such as a node not answering, sit above the table (`FleetFaults`). A fault is one line: icon, subject, short cause and a Fix button that opens its steps inline. At most three show, then "N more". The Administration health card uses the same component (`Faults`).

## Cluster tabs

- **Faults.** `Faults`, `Fault` and `Problem` (`ui.tsx`) are the only fault list: the fleet, Administration, the Machines placement map and a cluster's Health use them. A node that does not answer is built once, in `unreachableProblem` (`offline-nodes.tsx`). A fault shows once on a page, worst first, with its next step behind Fix. Only a fault with a step Kubehenge can give (a command, a setting or a link to where it is done) has the button Fix. Any other says Details, and one fix is worded once, from `fault-steps.ts` or the server. A fault that touches a host names the clusters on it.
- **Summary.** It leads with a `.glance` strip: ready machines, the CPU and memory in use, the last backup and the certificates. Facts the header already shows are not repeated. The rest is a `.summary-columns` list that fills the width in columns. Add-on changes waiting are their own `.box` with the Apply now button beside the text.
- **Health.** The page leads with the verdict and the faults, then the `.glance` strip. A panel with nothing to show is not drawn: a read that failed is one line (`ReadNote`). Nodes and Events follow. What only support needs (add-ons, Cluster API, raw conditions) sits behind one `.support` disclosure. The event source is a `.segmented` set of buttons, never a select. "Read at" shows only when the read is stale. The Certificates tile shows on a healthy cluster too.
- **Machines.** Pools and Machines are two headed `.box` tables with the same columns for their actions. The pool is named the same in the Pools table, the Machines table and the CLI. A taint's key, value and effect are explained in the `Info` on the heading.

## Blocked actions

An action that cannot start now says so before the user begins, never after they have filled in a form. The server decides: each view a page already polls (setup, templates, a cluster, a cluster class) carries a `blocked` map of action to `{why, link}`, built from the same checks its handlers refuse with, so the CLI and kubectl meet the same guard.

- **The reason names what is in the way** ("Upgrading to v1.37.2", "Template build under way"), never "Run under way", and `link` leads to its page: the run's, or the Administration step that clears it. The text comes from the run itself (`holding` in `availability.go`).
- **One reason per group.** The buttons of a group are off (`GateButton` in `blocked.tsx`, the reason as their title and description) and `Reason` shows the reason once beside the group, as a link. A cluster's header shows it once under its buttons, in muted text, unless it only names a run whose line the page shows.
- **A form's page shows it first.** The create form puts the reason above every field and on the Create button.
- **Off looks off.** A button off for a stated reason (`GateButton` with a reason) is flat and dashed in the dim text colour, never a faded fill. It stays in the keyboard's reach and shows the reason beside it on hover and on focus. A button that is off with no reason, such as a wizard step not yet reachable, stays quiet and faded, and Back is not shown on the first step. Check a new button in both themes.
- **The server refuses too.** Creating a cluster (while the management cluster is applying, upgrading or restoring, or with no Proxmox VE node reachable) and changing a cluster that is upgrading or under another run (scale, upgrade, pools, options, add-on changes, backup, restore, delete) answer 409 with the same reason, whichever way they come. Velero not answering blocks backing up, restoring and deleting a backup.
- The Ctrl K entry stays listed, off, after the entries that can run, with the same reason, and no entry appears twice.
- A page with a blocked action polls at the running pace, so the button returns by itself once the reason clears.
- The CLI prints the same reason and exits non-zero before it asks or sends anything.
- A new action adds its key to the server's map, never a rule in the frontend.

## Layout guard

`make ui-flows` runs `web/flows/layout.flow.ts`: every view, tab, dialog, menu and state the demo offers, at 1024, 1280, 1440, 1920 and 2560px, light theme. No control may overlap another control or a line of text, no content may be cut off by an overflowing parent, and neither the page nor a card may scroll sideways. Fix a finding in the shared piece, never for one view.

- The account controls fold behind one button below 1100px.
- Below 1100px the open Runs menu is a sheet over the whole page, never over part of it.
- A table fits its card by wrapping its long cells. Wide tables use `stack-wide`.
- A cluster's pages stay one column at any width, since two columns left each panel about 550px, too narrow for a table.
