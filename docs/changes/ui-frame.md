### Changed

- **Interface frame:** every page sits in one centred column of the same width. The Runs panel is a drawer that starts folded and stays as you leave it. The top bar shows the management cluster's state.
- **Fleet list:** a column for the distribution, a capped table, a Hosts column and a filter that matches only words the row shows (name, state, host, and Paused is a badge) and fleet-wide faults above the table. Each fault is one line with a Fix button that opens its steps, three at most, and Administration shows the same faults.
- **Fleet rail:** the rail of clusters shows on every page, the Clusters page included. Under 900px a button in the top bar opens it as a drawer. The fleet table folds the distribution under the version beside the rail, so it fits from 1024px up.
- **Runs where you are:** the top bar's Running entry names the run under way with its phase and a live clock. The page a run belongs to (a cluster, Templates, the management cluster) shows its progress: the steps done, current and next, the first error pinned, and the log one click further. A management cluster apply or removal and a template build report their steps from what they already log.
- **Cluster header:** one primary action, two neutral ones and a More menu that holds the downloads. Pause says it acts at once and asks first. Support bundle and the CA certificate are in the palette.
