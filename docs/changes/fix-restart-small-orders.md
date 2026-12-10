### Fixed

- **Restarts:** a restart of the controller during a Talos node upgrade, a management upgrade token's removal or a state import no longer leaves a node waiting for a reboot that never came, a token that cannot be forgotten, or an import that refuses its own retry.
