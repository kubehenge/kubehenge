### Fixed

- **Templates on node-local storage:** the host choice and the volume report now judge the template build that machines are cloned from, not the newest one, so a scale-out no longer stalls at clone on a node that lacks the picked build. The weekly template build skips nodes where the build storage is not active with disk images, and says which.
