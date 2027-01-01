### Fixed

- **Monitoring:** Grafana has ten minutes for its first start. On a slow or busy node it could be restarted before it was up, over and over.
- **Grafana sidecars:** each now has its own health port, so neither logs that port 8080 is taken.
