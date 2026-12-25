### Fixed

- **HA and deleting machines:** a control-plane VM that cannot be added to HA no longer stops another one from being deleted.
- **Stuck deletes:** a control plane whose delete waits over 20 minutes on HA now says that Kubehenge has yet to take its VM out of HA.
