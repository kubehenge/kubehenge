### Changed

- **Command line usage:** every usage line writes its placeholders in capitals, the cluster as `NAME`, and a command run without a required flag says which one and where the help is.
- **One output flag:** every command that prints data takes `-o, --output json|yaml`, the appliance commands too, and `--json` is gone. `cluster get`, the etcd snapshot lists and `appliance settings get` take it as well. The flag that wrote a file under `--output` is `-f, --file` now, on `cluster export`, `appliance export` and `diagnose`.
- **No stray logger notice:** a command no longer prints controller-runtime's "log.SetLogger(...) was never called" notice and stack trace.
- **Hidden controller flags:** their placeholders are in capitals too.
- **One file flag:** the etcd snapshot downloads write their file with `-f, --file`, as `export` and `diagnose` do.
