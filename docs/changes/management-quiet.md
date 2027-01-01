### Fixed

- **Unused cluster types:** Cluster API no longer logs errors for the templates of cluster types no cluster uses. Their ClusterClasses are paused until the first cluster of the type.
- **Management health:** a controller that is still starting, such as the backup store right after set-up, no longer turns the cluster Degraded or sends a notification.
- **API server restart:** the appliance no longer logs an error when the returning API server refuses it for a moment. A refusal that lasts a minute is still logged.
