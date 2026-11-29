### Changed

- **Firewall:** a cluster started from another that never set it starts with it on.
- **Site settings:** a new cluster's search domains and registry mirrors start from them. The Trusted CAs field says that empty means the site CA.
- **Confirm:** it warns that no backups run until a key is stored and reads memory as needed against free. It has one YAML control with the copy button inside it.
- **Address families:** they read "Dual stack, IPv4 primary" and "Dual stack, IPv6 primary". Pod Security Admission and Namespace labels explain themselves.
- **Add pool:** the dialog shows memory in GiB. The Cluster keeps MiB.
- **Kubernetes version:** a cluster started from another takes its version when it is still offered, else the stable one with a note.
- **Pod security:** its Kubernetes level is named so. In Wait for node, 0 reads as waiting for ever.
- **Backups:** they offer Daily, Every 12 hours and Weekly, with Custom for a cron schedule. The time zone is typed with the known zones as suggestions, and only those are accepted.
- **Identity providers:** they are a section of the Policies step, so the wizard has six steps. The etcd limit shows on Confirm only when changed.
- **Help icon:** the one beside add-on resources reads as an i, and the Headlamp card no longer repeats its heading.
