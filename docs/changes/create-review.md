### Changed

- A cluster started from another that never set the firewall starts with it on.
- A new cluster's search domains and registry mirrors start from the appliance's site settings, and the Trusted CAs field says that empty means the site CA.
- Confirm warns that no backups run until a key is stored, reads memory as needed against free, and has one YAML control with the copy button inside it.
- Address families read "Dual stack, IPv4 primary" and "Dual stack, IPv6 primary". Pod Security Admission and Namespace labels explain themselves.
- The Add pool dialog shows memory in GiB. The Cluster keeps MiB.
- A cluster started from another takes its Kubernetes version when it is still offered, else the stable one with a note.
- The Kubernetes level of Pod security is named so. Wait for host is now Wait for node, and 0 reads as waiting for ever.
- Backups offer Daily, Every 12 hours and Weekly, with Custom for a cron schedule. The time zone is typed with the known zones as suggestions, and only those are accepted.
- Identity providers are a section of the Policies step, so the wizard has six steps. The etcd limit shows on Confirm only when changed.
- The help icon beside add-on resources reads as an i, and the Headlamp card no longer repeats its heading.
