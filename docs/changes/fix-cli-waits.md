### Fixed

- **CLI:** `cluster create`, `change`, `upgrade` and `delete` wait until the cluster is ready, upgraded or gone, and exit non-zero with the reason on failure. `--no-wait` returns at once.
- **CLI:** `cluster wait NAME --for ready|upgraded|deleted` waits for a change made elsewhere, such as by GitOps.
- **CLI:** `appliance upgrade`, `settings set`, `settings apply` and `cancel` wait until the run ends and exit non-zero when it failed or rolled back.
- **CLI:** a wait keeps going through errors the controller retries, shows each once and names the last at the timeout. A cluster that is not found ends it at once, as success for `deleted`.
