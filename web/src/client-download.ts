const repository = "https://github.com/kubehenge/kubehenge";

// A development build has no release of its own.
export const releaseAddress = (version: string): string =>
  `${repository}/releases/${version === "dev" ? "latest" : `tag/v${version}`}`;

/** A release file of the command line: rest is the system and processor, and the ending. */
export const cliFile = (version: string, rest: string): string => `kubehenge-cli_${version}_${rest}`;

/** The MCP bundle of a release, or the newest release's page for a build without one. */
export const bundleAddress = (version: string): string =>
  version === "dev"
    ? releaseAddress(version)
    : `${releaseAddress(version).replace("/tag/", "/download/")}/${cliFile(version, "all.mcpb")}`;
