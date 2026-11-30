### Changed

- **Proxmox VE CA fix:** the health fix fetches the CA from a node and installs it in one command. The etcd disk fix no longer repeats the advice the fault already gives.
- **Reboot readiness:** `kubehenge appliance ready-for-reboot` lists a node that does not answer as Unknown, as the interface does.
