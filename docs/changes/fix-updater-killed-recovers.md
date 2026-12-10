### Fixed

- **Appliance upgrades:** an upgrade whose updater was killed, by running out of memory or after a stuck download, no longer leaves the interface showing "updating" until it restarts. The updater's unit now undoes a cut-off upgrade and restarts the interface as soon as the run ends. An upgrade stopped while it checked the new release now restarts the interface on the old one it puts back.
