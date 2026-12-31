### Fixed

- **Automatic upgrades:** nobody is locked out during the check or the download. A release that was rolled back is not installed again every night.
- **Release index:** an index that does not answer no longer makes the whole interface hang.
- **Upgrade hour:** until upgrade settings are saved, it is in the site time zone, no longer always UTC. A clock that was once ahead no longer stops automatic upgrades.
- **Notifications:** an old failed run is no longer sent again and again.
- **Cluster Mesh:** two linked clusters made at once no longer show one of them with an error for a moment.
