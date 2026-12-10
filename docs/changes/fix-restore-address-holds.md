### Fixed

- **Restore:** a worker VM that a restore of the management cluster forgot keeps its address. The controller refuses that address to a new machine, holds it until the VM is deleted, and never renames a VM that is not the machine's own. Holds need **Nodes' boot logs** on.
