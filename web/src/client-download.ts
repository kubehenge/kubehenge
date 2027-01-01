const repository = "https://github.com/kubehenge/kubehenge";

export const releaseAddress = (version: string): string =>
  `${repository}/releases/${version === "dev" ? "latest" : `tag/v${version}`}`;

export const cliFile = (version: string, rest: string): string => `kubehenge-cli_${version}_${rest}`;

export const bundleAddress = (version: string): string =>
  version === "dev"
    ? releaseAddress(version)
    : `${releaseAddress(version).replace("/tag/", "/download/")}/${cliFile(version, "all.mcpb")}`;
