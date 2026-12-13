### Fixed

- **HA and deleting machines:** a control plane whose HA resource cannot be added no longer keeps a deleting control plane's hook from being released.
- **Stuck deletes:** a control plane held by the HA hook for over 20 minutes now says it waits for Kubehenge to take its VM out of HA.
