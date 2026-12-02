### Fixed

- **Installer failures:** a failed install prints the last 50 lines of the service's journal before it removes the container. The install log says why the run gave up.
- **Setup release metadata:** a failed fetch of Sigstore's release metadata (TUF) names the fetch and its address ahead of the network or certificate error.
