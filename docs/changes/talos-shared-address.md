### Fixed

- **Talos clusters:** replacing the control plane that holds the shared API address no longer leaves the API away for a minute. The old node gives the address up before it leaves etcd.
