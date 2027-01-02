### Fixed

- **Setup progress:** on a first install the bar read **Apply** done within a minute. It now follows the whole run and names what a long step waits for.
- **Apply log:** OpenTofu's warnings about the appliance's own partial runs are left out.
- **Controller image:** after an upgrade, the management cluster gets the new release's controller, not a `controllerImage` saved under an older one.
- Download log and Copy log: the whole log of a run, no longer only its last 500 lines.
- Who did what: Kubehenge's own runs and Talos are no longer listed as the person "admin" using kubectl.
