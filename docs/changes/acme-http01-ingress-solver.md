### Changed

- **ACME HTTP-01:** the challenge is answered through a temporary Ingress of Traefik's class in the certificate's namespace, not a Gateway API route, so it holds beside any application's own Ingress.
