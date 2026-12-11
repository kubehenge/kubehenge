### Fixed

- **Installer:** on a network with only an IPv6 subnet, an SDN VNet or a bridge whose node address is IPv6, the installer now offers that subnet and its gateway for a static IPv6 address. Before, it offered nothing and the user had to type both. A network with an IPv4 subnet is unchanged.
