const repository = "https://github.com/kubehenge/kubehenge";

export const releaseAddress = (version: string): string => `${repository}/releases/tag/v${version}`;

/** A release file of the command line: rest is the system and processor, and the ending. */
export const cliFile = (version: string, rest: string): string => `kubehenge-cli_${version}_${rest}`;
