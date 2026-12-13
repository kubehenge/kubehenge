### Fixed

- **Management cluster:** an apply no longer fails at once when a chart registry is briefly down. It runs again, up to three times in all, as it already does after an etcd stall.
