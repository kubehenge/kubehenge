### Fixed

- Deleting a paused cluster in the interface or with `kubehenge cluster delete` now resumes it, so the deletion finishes.
- A paused cluster deleted with kubectl now says that it is paused and how to resume it.
