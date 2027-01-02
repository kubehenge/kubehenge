### Fixed

- Syslog and OTLP log outputs queue up to 128 MiB of lines on each node's disk, so lines wait out an outage and a restart of Alloy. A full queue drops the newest.
- Loki log outputs keep the last 2 hours on the node's disk and send until the output answers. Each takes at most 100 lines a second from each collector.
- A syslog output with an IPv6 address connects.
- The descriptions of `api_audit_log` say that the API server's audit log holds nearly every request, not only the changes people make.
