### Added

- **Cancel** stops the management cluster's apply or removal under way, after a confirmation, and `kubehenge appliance cancel` does the same. The run ends as failed, OpenTofu saves its state, and applying again carries on from it.
- **Copy log** and **Download log** on a run's progress and on a failed run, for a bug report.
