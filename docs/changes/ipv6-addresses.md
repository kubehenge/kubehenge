### Fixed

- **IPv6:** a link-local IPv6 gateway without a node address range is refused with a message that says to give one.
- **IPv6:** a GitOps ssh:// source with an IPv6 address now matches its known_hosts line, and the interface shows an IPv6 API endpoint in brackets.
- **IPv6:** a registry mirror given as an IPv6 address in brackets is accepted.
- **IPv6:** a BGP router at the API endpoint is refused however either address is written.
