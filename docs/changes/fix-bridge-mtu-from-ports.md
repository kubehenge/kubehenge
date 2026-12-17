### Fixed

- **Networking:** a bridge that lists no MTU now takes the smallest MTU of its ports, as Linux does. A cluster MTU of 9000 on a bridge over a jumbo-frame bond is no longer refused.
