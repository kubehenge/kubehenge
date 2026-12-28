### Before you upgrade

- The upgrade to this release still signs everyone out, and later ones do not. A rollback asks for a new sign-in.

### Changed

- A browser sign-in survives upgrades and restarts of the interface. It lasts while in use, ending after 8 hours unused or 30 days in all.
- To change those times, set `KUBEHENGE_SESSION_IDLE_TIMEOUT` or `KUBEHENGE_SESSION_MAX_AGE` ([install](install.md#sign-in)).
- Administration shows both times.
