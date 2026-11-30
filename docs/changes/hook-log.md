### Fixed

- **Failed management cluster apply:** when a wait hook gives up, the run's log shows the end of the failed pod's log and the error names the provider and the reason, not only that the Job's retries ran out.
