### Fixed

- **Proxy:** a changed proxy address, password or authority restarts the operator, the Add-on Provider for Helm and the controller, which kept the old one.
- **Setup:** the DNS check fails only when every server answered and none resolved the name. It also checks the proxy host and warns when a server that denies a name comes first.
- **Setup:** a proxy host that nodes cannot carry, such as one with an underscore, is refused.
- **Setup:** the proxy address defaults to the Proxmox VE host's proxy, without its credentials. A proxy that answers 407 is reported once as asking for a login.
- **Management cluster:** the DNS servers are set in the nodes' resolver, in order, next to the search domains.
