### Fixed

- **CLI health:** `kubehenge appliance status` shows the management cluster's health as the interface does, Healthy, Degraded, Down or Not answering, and `-o json` carries it as `health`.
- **CLI certificate:** `appliance certificate self-sign`, `appliance-ca` and `reset` ask before they replace the certificate, and `--yes` skips the question.
- **CLI templates:** `template delete --build` with a build that does not exist fails and names it.
- **CLI sign-in:** a flag that only the direct way takes, such as `--pool`, no longer makes a signed-in command say it is not signed in. The error names the flag and what it needs.
- **CLI paused clusters:** `cluster upgrade` and the changes of `cluster scale` and `update` tell that a paused cluster carries out nothing until it is resumed.
