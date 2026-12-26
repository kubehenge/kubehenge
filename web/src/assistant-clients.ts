export type Way = "browser" | "key";

export interface Step {
  say: string;
  code?: string;
}

export interface AssistantClient {
  name: string;
  ways: readonly Way[];
  trust: string;
  keep: string;
  steps: (url: string, way: Way, privateCA: boolean) => Step[];
}

const keyVariable = "KUBEHENGE_KEY";

const json = (value: unknown): string => JSON.stringify(value, null, 2);
const inStore = "Trust the CA in the system store";
const inShell = `Set ${keyVariable} in your shell to this key. It shows once.`;
const inEnvironment = `Set ${keyVariable} in your user environment to this key. It shows once.`;

const perShell = (command: (bearer: string) => string): Step[] => [
  {
    say: "Add the server in bash or zsh",
    code: command(`Bearer $${keyVariable}`),
  },
  { say: "Or in PowerShell", code: command(`Bearer $env:${keyVariable}`) },
  { say: "Or in cmd", code: command(`Bearer %${keyVariable}%`) },
];

const claude: AssistantClient = {
  name: "Claude Code",
  ways: ["browser", "key"],
  trust: `${inStore}, or set NODE_EXTRA_CA_CERTS`,
  keep: inShell,
  steps: (url, way) => {
    const add = `claude mcp add --transport http --scope user kubehenge ${url}`;
    return way === "key"
      ? perShell((bearer) => `${add} --header "Authorization: ${bearer}"`)
      : [
          { say: "Add the server", code: add },
          { say: "Sign in", code: "claude mcp login kubehenge" },
        ];
  },
};

// Claude Desktop connects to an added address from Anthropic's servers, so a private one needs the bridge.
const desktop: AssistantClient = {
  name: "Claude Desktop",
  ways: ["key"],
  trust: "Save the CA file for --ca",
  keep: "Save this key to a private file. It shows once.",
  steps: (url, _, privateCA) => {
    const ca = privateCA ? ["--ca", "/home/alice/kubehenge-ca.pem"] : [];
    const args = ["mcp", url, "--key-file", "/home/alice/.kubehenge-key", ...ca];
    return [
      { say: "Install kubehenge from the latest release" },
      {
        say: "In Settings, Developer, Edit Config, add",
        code: json({
          mcpServers: {
            kubehenge: { command: "/usr/local/bin/kubehenge", args },
          },
        }),
      },
      {
        say: "Use your own full paths. On Windows, name kubehenge.exe and double each backslash.",
      },
      { say: "Quit Claude Desktop completely, then start it again" },
    ];
  },
};

const codex: AssistantClient = {
  name: "Codex",
  ways: ["browser", "key"],
  trust: `${inStore}, or set CODEX_CA_CERTIFICATE`,
  keep: inShell,
  steps: (url, way) =>
    way === "key"
      ? [
          {
            say: "Add to ~/.codex/config.toml",
            code: `[mcp_servers.kubehenge]\nurl = "${url}"\nbearer_token_env_var = "${keyVariable}"`,
          },
        ]
      : [
          {
            say: "Add the server, with Codex 0.180.0 or later",
            code: `codex mcp add kubehenge --url ${url}`,
          },
          { say: "Sign in", code: "codex mcp login kubehenge" },
        ],
};

const vscode: AssistantClient = {
  name: "VS Code",
  ways: ["browser", "key"],
  trust: `${inStore}, then restart VS Code`,
  keep: inEnvironment,
  steps: (url, way) =>
    way === "key"
      ? [
          {
            say: "Add to ~/.copilot/mcp-config.json",
            code: json({
              mcpServers: {
                kubehenge: {
                  type: "http",
                  url,
                  headers: { Authorization: `Bearer \${${keyVariable}}` },
                  tools: ["*"],
                },
              },
            }),
          },
          { say: "Restart VS Code" },
        ]
      : [
          { say: "Run Chat: Open Customizations" },
          { say: "Under MCP Servers, add an HTTP server", code: url },
          { say: "Choose Copilot Global, then Authenticate" },
        ],
};

const cursor: AssistantClient = {
  name: "Cursor",
  ways: ["browser", "key"],
  trust: inStore,
  keep: inEnvironment,
  steps: (url, way) => [
    {
      say: "Add to ~/.cursor/mcp.json",
      code: json({
        mcpServers: {
          kubehenge:
            way === "key"
              ? {
                  url,
                  headers: { Authorization: `Bearer \${env:${keyVariable}}` },
                }
              : { url },
        },
      }),
    },
    { say: "Restart Cursor" },
    ...(way === "browser" ? [{ say: "Sign in from Cursor's MCP settings" }] : []),
  ],
};

const gemini: AssistantClient = {
  name: "Gemini CLI",
  ways: ["browser", "key"],
  trust: `${inStore}, and set NODE_USE_SYSTEM_CA=1`,
  keep: inShell,
  steps: (url, way) =>
    way === "key"
      ? perShell(
          (bearer) =>
            `gemini mcp add --transport http --scope user --header "Authorization: ${bearer}" kubehenge ${url}`,
        )
      : [
          {
            say: "Add to ~/.gemini/settings.json",
            code: json({
              mcpServers: {
                kubehenge: {
                  httpUrl: url,
                  oauth: { allowPrivateNetwork: true },
                },
              },
            }),
          },
          { say: "Sign in from Gemini CLI", code: "/mcp auth kubehenge" },
        ],
};

export const assistantClients: readonly AssistantClient[] = [claude, desktop, codex, vscode, cursor, gemini];
