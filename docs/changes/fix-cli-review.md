### Fixed

- **CLI:** `settings set` and `settings apply` send an unchanged settings file too, so a rerun after a failed apply works.
- **CLI:** a change to a paused cluster ends once it is stored and says it takes effect on resume, instead of waiting.
- **GitOps:** the forge is asked about a deploy key at most once in 20 seconds, however many ask.
- **GitOps:** a new deploy key waits beside the old one, which the cluster keeps using until the forge takes the new one.
