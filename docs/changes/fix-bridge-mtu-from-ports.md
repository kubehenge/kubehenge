### Fixed

- **Networking:** a bridge that lists no MTU now has the smallest MTU of its ports, as Linux gives it, instead of 1500, so a cluster interface MTU of 9000 on a bridge over a jumbo-frame bond is no longer refused.
