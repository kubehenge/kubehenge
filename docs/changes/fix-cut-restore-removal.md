### Fixed

- **Restores:** a restore step still running on a node after a controller restart is waited for, and no control plane is started under it.
- **Removal:** a removal cut off part way can be run again, and an apply waits until it has ended.
- **Certificates:** `install.sh --certificate` puts the certificate and key in place together, so a cut-off leaves a pair that starts.
