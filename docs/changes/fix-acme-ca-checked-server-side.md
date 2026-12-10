### Fixed

- **Certificates:** a certificate authority for the ACME server that holds no PEM certificate, or holds a private key, is now refused whichever way it is set, as the interface already did.
