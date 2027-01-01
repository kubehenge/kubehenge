### Added

- **Saved, not applied:** `kubehenge appliance settings` and assistants now say when a run stored the management settings but did not finish applying them.

### Fixed

- **Assistants:** a change made from settings read before someone else saved is refused, so the assistant reads them again.
- **Approvals:** an assistant's waiting change to the management settings no longer undoes what others saved meanwhile. If the same setting changed, ask again.
- **Upgrade and backup settings:** through the API, a save that names an outdated version is now refused.
- **CLI:** `appliance settings set` and `apply` read the settings again and retry once when someone else saved meanwhile.
