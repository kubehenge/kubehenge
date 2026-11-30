### Changed

- **Cluster Summary:** it drops what the header shows, sets the rest in columns and gives add-on changes their own card.
- **Cluster Health:** faults come first, each once with its next step. Empty panels fold, and the raw conditions sit behind one "For support" disclosure.
- **Health events:** the event source is a set of buttons.
- **Machines:** both tables have headings and aligned columns, each machine shows its pool, and "Add pool…" is the primary action.
- **Fix and Details:** a fault's button says Fix only where it opens a command, a setting or a link, and Details elsewhere.
- **Unanswering hosts:** a Proxmox VE node that does not answer is a fault with its fix. It names the clusters it touches and is never ready to reboot.
- **Host certificates:** a host's fault shows the command that renews its certificate. The token fault names the CA file's source.
- **Tables:** Health and Machines no longer clip on wide screens, and a taint keeps its value.
- **Certificates on Health:** Health shows when certificates expire.
