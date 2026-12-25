export type Way = "browser" | "key";

export interface Step {
  say: string;
  code?: string;
}

export interface AssistantClient {
  name: string;
  ways: readonly Way[];
  trust: string;
  steps: (url: string, way: Way) => Step[];
}

/** The environment variable every snippet reads the key from. */
export const keyVariable = "KUBEHENGE_KEY";

const bearer = `Bearer $${keyVariable}`;
const json = (value: unknown): string => JSON.stringify(value, null, 2);
const inStore = "Trust the CA in the system store";

const claude: AssistantClient = {
  name: "Claude Code",
  ways: ["browser", "key"],
  trust: `${inStore}, or set NODE_EXTRA_CA_CERTS`,
  steps: (url, way) => {
    const add = `claude mcp add --transport http --scope user kubehenge ${url}`;
    return way === "key"
      ? [{ say: "Add the server", code: `${add} --header "Authorization: ${bearer}"` }]
      : [
          { say: "Add the server", code: add },
          { say: "Sign in", code: "claude mcp login kubehenge" },
        ];
  },
};

const codex: AssistantClient = {
  name: "Codex",
  ways: ["browser", "key"],
  trust: `${inStore}, or set CODEX_CA_CERTIFICATE`,
  steps: (url, way) =>
    way === "key"
      ? [
          {
            say: "Add to ~/.codex/config.toml",
            code: `[mcp_servers.kubehenge]\nurl = "${url}"\nbearer_token_env_var = "${keyVariable}"`,
          },
        ]
      : [
          { say: "Add the server, with Codex 0.180.0 or later", code: `codex mcp add kubehenge --url ${url}` },
          { say: "Sign in", code: "codex mcp login kubehenge" },
        ],
};

const vscode: AssistantClient = {
  name: "VS Code",
  ways: ["browser", "key"],
  trust: `${inStore}, then restart VS Code`,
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
        ]
      : [
          { say: "Run Chat: Open Customizations" },
          { say: "Under MCP Servers, add an HTTP server", code: url },
          { say: "Choose Copilot Global, then Authenticate" },
        ],
};

const cursor: AssistantClient = {
  name: "Cursor",
  ways: ["key"],
  trust: inStore,
  steps: (url) => [
    {
      say: "Add to ~/.cursor/mcp.json",
      code: json({
        mcpServers: { kubehenge: { url, headers: { Authorization: `Bearer \${env:${keyVariable}}` } } },
      }),
    },
  ],
};

const gemini: AssistantClient = {
  name: "Gemini CLI",
  ways: ["browser", "key"],
  trust: `${inStore}, and set NODE_USE_SYSTEM_CA=1`,
  steps: (url, way) =>
    way === "key"
      ? [
          {
            say: "Add the server",
            code: `gemini mcp add --transport http --scope user --header "Authorization: ${bearer}" kubehenge ${url}`,
          },
        ]
      : [
          {
            say: "Add to ~/.gemini/settings.json",
            code: json({ mcpServers: { kubehenge: { httpUrl: url, oauth: { allowPrivateNetwork: true } } } }),
          },
          { say: "Sign in from Gemini CLI", code: "/mcp auth kubehenge" },
        ],
};

export const assistantClients: readonly AssistantClient[] = [claude, codex, vscode, cursor, gemini];
