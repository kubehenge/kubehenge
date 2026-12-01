### Changed

- **Command line usage:** every usage line writes its placeholders in capitals, the cluster as `NAME`, and a command run without a required flag says which one and where the help is.
- **One output flag:** every command that prints data takes `-o, --output json|yaml`, and `--json` is gone.
- **One file flag:** commands that write a file name it with `-f, --file`, which replaces `--output` and `--out` there.
- **No stray logger notice:** a command no longer prints controller-runtime's "log.SetLogger(...) was never called" notice and stack trace.
- **Hidden controller flags:** their placeholders are in capitals too.
