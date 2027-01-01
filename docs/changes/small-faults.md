### Fixed

- **Management node moves:** the appliance now checks again right before it applies a move. A volume's disk attached in the meantime stops the run with the reason, and no node moves.
- **Custom ACME directory:** the appliance's certificate settings now take a CA bundle over 64 KiB. Before, saving it failed with "malformed request".
