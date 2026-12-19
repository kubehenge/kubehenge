### Fixed

- **Add-ons:** switching an add-on on while its removal still runs now waits for the removal instead of rewriting the proxy.
- **Add-ons:** a fixed chart from a new release is no longer held behind a closed upgrade window while the add-on's release is not Ready.
- **Health:** a removal or install that does not finish, and cluster resources that do not apply, show as warnings after a while.
- **Health:** failed and stuck add-on rows name `kubectl describe helmreleaseproxy`, and silent removal waits log what they wait for.
