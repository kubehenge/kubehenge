### Changed

- The installer refuses an `--mtu` above its bridge's MTU and a `--vlan` on a bridge that is not VLAN aware, naming both values or the bridge. It reads the address and gateway of an Open vSwitch bridge from its internal port, so they are suggested as for a Linux bridge. Notices in the plain output wrap at word boundaries to the terminal's width.
