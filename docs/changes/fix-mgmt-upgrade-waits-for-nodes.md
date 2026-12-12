### Fixed

- **Management cluster:** the automatic upgrade waits until every management node answers, so that it no longer reboots a second control plane while one is already down.
- **Management cluster:** a shown wait for an unanswering node is cleared when the automatic upgrade is off, not due or not behind.
