### Changed

- The management cluster's admin talosconfig can be downloaded from the start of its first run, while the run goes on and after it failed. The setup page's "Download admin talosconfig" button no longer waits for the run to end, so a stuck first install can be repaired with `talosctl`.
