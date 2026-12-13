### Fixed

- **DNS servers:** a change of the cluster's DNS servers now replaces the nodes, as a change of the MTU or the search domains does, so running nodes no longer keep the old resolver.
- **Talos node names:** with a name prefix, a Talos node's host name now carries the prefix, as its VM's name and the other distributions' host names do.
- **Search domains:** the search domains also reach nodes whose `nmcli` names the connection type `ethernet`.
