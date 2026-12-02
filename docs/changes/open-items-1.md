### Fixed

- **Installer failures:** a failed install prints the last 50 lines of the interface service's journal before it removes the container, and the install log says why the run gave up before the removal.
- **Setup release metadata:** a setup that fails fetching Sigstore's release metadata (TUF) names the fetch and its address ahead of the network or certificate error.
