### Fixed

- **Talos:** a template build whose pod was killed no longer leaves an unfinished VM that blocks every retry. A refresh removes such a VM once it is older than a build can take.
