### Internal

- **Tests:** The appliance upgrade lane scales the cluster's workers to none while the control plane rolls, so five guests no longer share the runner's memory. It allows the management cluster's add-ons' one-off errors while its API server restarts.
