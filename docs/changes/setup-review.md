### Changed

- The first-run setup shows a storage's fault beside the field that chose it, once the check has it, and lists a storage once. The warning that management VMs share Proxmox VE nodes shows on Placement.
- A last **Review** step lists nodes, storages and addresses before **Create management cluster**.
- After the gateway changes, the node address hint follows it and a DNS server outside the new network gets a warning. The API address shows its error or its hint, not both.
- Next and Back keep the step tabs in view. The first step has no Back, and **Set up Kubehenge** comes before **Restore from an export**, whose dialog now reads **Restore from export** with a styled file button.
- The wizard drops bare "Optional" hints and "(default)" suffixes, and the backup volume is named once under **Backup targets**.
