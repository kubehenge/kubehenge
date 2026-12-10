### Fixed

- **Proxy and Site CA:** the appliance's certificate orders reach the ACME directory, and its backup targets (S3 included), through the saved proxy and Site CA.
- **Headlamp:** it gets the saved proxy, and trusts the Site CA for an identity provider that names no CA of its own.
- **Installer:** the appliance's apt uses a proxy that only the shell's environment names, and a failed install names the proxy.
- **Site CA check:** it now also reads the chains of quay.io and docker.io.
