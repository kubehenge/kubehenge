### Fixed

- **Pod Security warnings:** the Cluster API operator now runs at the restricted level, so restarting it prints no warning. The end-to-end tests fail on any pod short of that level.
