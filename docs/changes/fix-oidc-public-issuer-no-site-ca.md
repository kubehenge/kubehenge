### Fixed

- **Identity providers:** the site CA is no longer added to a provider for every cluster whose issuer is public, such as Google, Entra ID or Okta, so signing in through it works again. The appliance checks the issuer with the system's roots when the settings are saved. A provider that does not verify still gets the site CA. One that cannot be reached keeps its last saved answer, and the run says so.
