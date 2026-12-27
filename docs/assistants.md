# AI assistants

An AI assistant can read your clusters and change them through Kubehenge. It connects over the Model Context Protocol (MCP) to one address on the appliance:

```text
https://kubehenge.example.org/mcp
```

Put your appliance's address in place of `kubehenge.example.org`. Any client that speaks MCP can connect.

Each assistant acts for one person. It never has more rights than that person has in Proxmox VE. On top of those rights, switches say what it may do.

To stop one at once, open **Assistants** and press **Stop** ([stop an assistant](#stop-an-assistant)).

What the assistant reads goes to the company or computer that runs its model. Decide what that may include before you connect one.

## Before you start

- **Proxmox VE.** Keep `libpve-access-control` at 9.2.1 or newer. The Assistants page names an older node. Nothing is blocked.
- **The address.** Signing in through the browser needs the appliance's [public address](upgrading.md#the-public-address). Without one, only keys work.
- **The certificate.** A client that connects by address must trust it ([below](#company-and-private-certificates)). [The bridge](#the-bridge) asks you instead.

## What an assistant can do

| Category | What is in it |
| --- | --- |
| Read | See clusters, health, history, backups, templates, capacity and the appliance. Plan a change without making it. |
| Logs | Read the logs of pods, backups and restores. |
| Secrets | Get a cluster's kubeconfig and a machine's boot log. |
| Care | Pause, cordon, silence alerts, defragment etcd, test notifications. |
| Backup | Back up a cluster, take etcd snapshots of a cluster or the management cluster. |
| Scale | Add nodes to a pool. |
| Create | Create clusters. |
| Upgrade | Upgrade clusters and continue a held upgrade. |
| Settings | Change settings that lose nothing and widen no trust. |
| Repair | Remove, reboot and replace machines. |
| Destroy | Delete clusters and backups, restore, recover a control plane, and change settings that lose data. |
| Trust | Change what can run code, weaken a guard or send data somewhere new. |
| Platform | Upgrade or back up the appliance, change the management cluster, build, roll out and delete templates. |

Each action has its own switch: **Off**, **Ask me** or **Allowed**. Read, Logs and Secrets are only **Off** or **On**.

A switched-off action is not offered to the assistant. It can tell you which actions are off and where to switch them on.

### What no assistant can do

No switch gives an assistant any of these:

- Approve a request or change a switch, a read-only mark, a key or a grant.
- Sign in, make API tokens or store a credential.
- Accept upgrade findings.
- Manage certificates or the state passphrase.
- Download support bundles, talosconfig or etcd snapshots.
- Set up, take over, export, import, recover or remove the management cluster.
- Open Headlamp or a console.

No action takes a secret from the assistant. A change that needs one always waits for you. You enter the secret on the normal page.

## Choose what it may do

You choose when you connect an assistant. Nothing is chosen for you.

| | Look only | Ask me first (recommended) | Routine on its own | Full control |
| --- | --- | --- | --- | --- |
| Read, Logs | On | On | On | On |
| Secrets | Off | Off | Off | Off |
| Care, Backup | Off | Ask me | Allowed | Allowed |
| Scale, Create, Upgrade, Settings, Repair | Off | Ask me | Ask me | Allowed |
| Trust, Platform, Destroy | Off | Ask me | Ask me | Allowed (see below) |

- **Look only** suits questions such as "why is this cluster unhealthy?".
- **Ask me first** lets the assistant prepare changes. Nothing changes until you approve it.
- **Routine on its own** lets it pause, silence, back up and the like without asking.
- **Full control** lets it change and delete clusters without asking.

You can set each category, or open its **Actions** and set single switches. The choice then shows as **Custom**. **Change** on the Assistants page does this later. An administrator can tick **Forbid allowed for everyone** there.

### Why full control is a bad idea

We strongly recommend that you do not use it. You have to tick a box to confirm it.

- An assistant can misunderstand you or make things up.
- It reads logs and names that others can write. Such text can hold instructions, and the assistant may follow them.
- Deleted data may not come back.
- You remain responsible for everything it does.

### Changes that lose something

Some changes lose a cluster, a machine, a volume, a backup or a snapshot, or cut a backup setting. Replacing one worker in a healthy pool does not count. You choose for each assistant what an **Allowed** one does:

| Choice | What happens |
| --- | --- |
| At once | The change runs. Deleting a cluster still waits 15 minutes, while its backup is taken. |
| Wait 15 minutes, with Cancel (recommended) | It shows in **Approvals** with its time and **Cancel**. Every notification target gets a notice with a link there. |
| Ask me | It waits for your approval. |

**Change** on the Assistants page switches it later.

Deleting a cluster takes a fresh backup first. With no backup target, it runs after its 15 minutes and the request says there is no backup. With an incomplete backup, it waits for approval.

An allowed change also waits for you when the upgrade checks found something nobody has accepted, or when it needs a secret. A weaker guard, losing every worker, an unhealthy cluster or another cordoned node does not stop it. The preview and **Activity** say so.

### Keep one cluster read-only

On the cluster's page, under **Assistants**, tick **Read only for assistants**. No assistant can then change it, roll a template out to it, or get its kubeconfig or boot log. It needs `VM.Allocate` on the cluster's pool. Lifting the mark needs a sign-in in the web interface. The mark is stored with the cluster, so a restored appliance still knows it.

## Secrets and logs

**Secrets** is off unless you switch it on by hand.

> With a kubeconfig the assistant can do anything in the cluster, past every switch here. It keeps working after you stop or remove the assistant.

Kubehenge hands the file over in the answer and does not keep it. Kubehenge has no way to revoke it. It works until its certificate expires.

**Logs** is on in every choice. Logs can hold passwords, and they can hold instructions planted for an assistant to read. Kubehenge redacts what it recognises, but it can miss things. With **Logs** off, text written by a workload is left out of every answer.

## Connect an assistant

There are two ways to prove who the assistant is:

- **Browser** (OAuth). You give the client only the address. It opens Kubehenge's consent page in your browser.
- **API key.** The assistant sends a key with every request, as `Authorization: Bearer <key>`. Treat it like a password and never commit it to a repository.

1. Sign in to Kubehenge. With an API token, the assistant acts with that token.
2. Open **Assistants** and choose **Connect an assistant…**.
3. Choose the client, then **Browser** or **API key**.
4. For a key: check the name, choose what it may do, then **Create key**. The key shows once, so copy it now.
5. Follow the steps the page shows, or your client's section below.
6. For browser sign-in: on the consent page, choose what it may do, then **Allow**. Allow it only if you started it just now. Kubehenge cannot check which program is asking. **Answer goes to** should say **This computer**, unless you know why not.

With any change on **Allowed**, you also choose [what happens when it deletes something](#changes-that-lose-something).

An assistant has no end date unless you pick one. **End date** in its row changes it, and the key stays. **New key** replaces the key and keeps the name, switches and end date. If a browser sign-in ends, sign in again from the same client. The assistant keeps its switches. The consent page names it. Tick **New assistant** to connect another computer beside it.

### The key on your computer

The examples read a key from the environment variable `KUBEHENGE_KEY`. This keeps it out of your shell history. Run it, paste the key and press Enter.

```sh
read -rs KUBEHENGE_KEY && export KUBEHENGE_KEY
```

In PowerShell:

```powershell
$env:KUBEHENGE_KEY = Read-Host -MaskInput
```

That lasts as long as the shell. For a client you start from a menu, set it in your user environment, then restart the client.

### Company and private certificates

An appliance often uses a certificate from the Proxmox VE CA, its own CA or your company's CA. The assistant's computer has to trust that CA.

1. Get the CA file. [Trusting a CA](upgrading.md#trusting-a-ca) says where the appliance's and the Proxmox VE CA are. For your company's CA, ask whoever runs it.
2. Add it to the computer's trust store, as described there.
3. If the client still refuses, point the client at the file as shown under its name below.

Never switch certificate checks off. A client that skips them hands your key to whoever answers.

### Private networks

Assistants that run on your own computer reach a private appliance as your browser does. Web and mobile assistants run on their maker's servers. They cannot reach an appliance on your private network, and a VPN on your computer does not help.

### Claude Code

Browser sign-in:

```sh
claude mcp add --transport http --scope user kubehenge https://kubehenge.example.org/mcp
claude mcp login kubehenge
```

You can also run `/mcp` inside Claude Code, choose `kubehenge` and sign in.

With a key, once [`KUBEHENGE_KEY` is set](#the-key-on-your-computer):

```sh
claude mcp add --transport http --scope user kubehenge https://kubehenge.example.org/mcp \
  --header "Authorization: Bearer $KUBEHENGE_KEY"
```

In PowerShell, write `$env:KUBEHENGE_KEY` and put the command on one line.

This saves the key in `~/.claude.json`. While a key header is set, Claude Code does not fall back to browser sign-in.

**Certificate:** Claude Code reads the operating system's trust store. If it still refuses, set `NODE_EXTRA_CA_CERTS` to the CA file before you start it:

```sh
export NODE_EXTRA_CA_CERTS=/home/alice/company-ca.pem
```

Check the connection with `/mcp`. [Claude Code's MCP guide](https://code.claude.com/docs/en/mcp).

### Claude Desktop and claude.ai

A connector added by address in claude.ai or Claude Desktop connects from Anthropic's servers, even in the desktop app. It cannot reach an appliance on your private network. For a public appliance, claude.ai signs in through the browser. So does ChatGPT, from OpenAI's servers.

For a private appliance, use Claude Desktop with the [bridge](#the-bridge). Anthropic offers [MCP tunnels](https://platform.claude.com/docs/en/agents-and-tools/mcp-tunnels/overview) on its Enterprise plan. We have not tested them with Kubehenge. [Anthropic's connector guide](https://claude.com/docs/connectors/custom/remote-mcp).

### Codex CLI

Use a current release of Codex.

Browser sign-in:

```sh
codex mcp add kubehenge --url https://kubehenge.example.org/mcp
codex mcp login kubehenge
```

With a key, put this in `~/.codex/config.toml`:

```toml
[mcp_servers.kubehenge]
url = "https://kubehenge.example.org/mcp"
bearer_token_env_var = "KUBEHENGE_KEY"
```

**Certificate:** if Codex refuses it, set `CODEX_CA_CERTIFICATE` to the CA file before you sign in ([Codex's note on CA bundles](https://learn.chatgpt.com/docs/auth)). [Codex's MCP guide](https://learn.chatgpt.com/docs/extend/mcp).

### Cursor

Browser sign-in: put this in `~/.cursor/mcp.json`, restart Cursor and sign in from its MCP settings.

```json
{
  "mcpServers": {
    "kubehenge": { "url": "https://kubehenge.example.org/mcp" }
  }
}
```

With a key:

```json
{
  "mcpServers": {
    "kubehenge": {
      "url": "https://kubehenge.example.org/mcp",
      "headers": { "Authorization": "Bearer ${env:KUBEHENGE_KEY}" }
    }
  }
}
```

**Certificate:** add the CA to the operating system's trust store and restart Cursor. If it still refuses, use the [bridge](#the-bridge).

Cursor's cloud agents do not read this file and cannot reach a private appliance. [Cursor's MCP guide](https://cursor.com/docs/mcp).

### Gemini CLI

Browser sign-in: put this in `~/.gemini/settings.json`.

```json
{
  "mcpServers": {
    "kubehenge": {
      "httpUrl": "https://kubehenge.example.org/mcp",
      "oauth": { "allowPrivateNetwork": true }
    }
  }
}
```

Then run `/mcp auth kubehenge` inside Gemini CLI. Without `allowPrivateNetwork`, Gemini CLI refuses to sign in at a private address. Leave it out for a public appliance. Sign-in needs a browser on the same computer.

With a key:

```sh
gemini mcp add --transport http --scope user \
  --header "Authorization: Bearer $KUBEHENGE_KEY" kubehenge https://kubehenge.example.org/mcp
```

This saves the key in the settings file.

**Certificate:** set `NODE_USE_SYSTEM_CA=1` to use the operating system's trust store. If that does not help, set `NODE_EXTRA_CA_CERTS` to the CA file. [Gemini CLI's MCP guide](https://github.com/google-gemini/gemini-cli/blob/main/docs/tools/mcp-server.md).

### VS Code

Run **Chat: Open Customizations** and choose **MCP Servers**, then **Add Server** (**+**). Give the HTTP address and choose **Global**, then **Copilot Global**. For browser sign-in, choose **Authenticate** when offered. <!-- spellchecker:disable-line: VS Code's own command name -->

With a key, edit `~/.copilot/mcp-config.json`:

```json
{
  "mcpServers": {
    "kubehenge": {
      "type": "http",
      "url": "https://kubehenge.example.org/mcp",
      "headers": { "Authorization": "Bearer ${KUBEHENGE_KEY}" },
      "tools": ["*"]
    }
  }
}
```

Older `.vscode/mcp.json` files use another format, which VS Code calls deprecated.

**Certificate:** add the CA to the operating system's trust store and restart VS Code. If it still refuses, use the [bridge](#the-bridge).

VS Code in a browser, a container or a remote session connects from the machine that runs the assistant. That machine needs the network route, the key and the CA. [VS Code's MCP reference](https://code.visualstudio.com/docs/agents/reference/mcp-configuration).

### The bridge

Some clients cannot connect by address, or will not trust your CA. `kubehenge mcp` runs on your computer, talks to the client directly and forwards to the appliance. It never skips the certificate check. It signs in through your browser or with a key.

1. [Download `kubehenge`](releasing.md#the-command-line-for-your-computer) for your computer.
2. Sign in, giving your assistant's name:

   ```sh
   kubehenge mcp connect https://kubehenge.example.org --client "Claude Desktop"
   ```

   Open the link it prints, sign in and press **Connect**. A browser opens by itself where there is one. When an assistant runs the command, it returns at once and the sign-in finishes in the background.
3. Tell the client to start the bridge with the same address and `--client`: `kubehenge mcp https://kubehenge.example.org --client "Claude Desktop"`.

You can also add the bridge first and ask the assistant to connect. It has a `connect` tool that returns the link.

The sign-in is kept in `assistants.json` in your user configuration folder, in a file only you can read.

**Certificate:** nothing goes into a trust store. If your computer does not trust the certificate, the assistant shows you its fingerprint and asks whether to trust it. Your answer is saved. When Kubehenge renews its certificate, the appliance proves it is the same one and nothing is asked. After a reinstall, a new certificate on a reverse proxy, or a renewal it cannot prove, you are asked again. A yes uses the saved sign-in with the new certificate. Someone in between causes the same question, so say no if you do not know why it came.

Behind a reverse proxy that Kubehenge does not trust, the sign-in asks whether there is one. If there is, the assistant answers with `--behind-proxy`.

An appliance on an older release cannot sign you in through the browser. Use a key.

#### With a key

A computer without a browser uses a key. Save it in a file only you can read and give the bridge `--key-file`. For Claude Desktop, choose **Settings**, **Developer**, **Edit Config**, and add:

```json
{
  "mcpServers": {
    "kubehenge": {
      "command": "/usr/local/bin/kubehenge",
      "args": [
        "mcp",
        "https://kubehenge.example.org",
        "--key-file", "/home/alice/.kubehenge-key",
        "--ca", "/home/alice/kubehenge-ca.pem"
      ]
    }
  }
}
```

- Use full paths. On Windows, write them as `C:\\Users\\alice\\...` and name `kubehenge.exe`.
- Leave out `--ca` when the computer already trusts the certificate. `--fingerprint` takes the SHA-256 fingerprint of the certificate or its CA instead.
- Without `--key-file`, the key comes from `KUBEHENGE_ASSISTANT_KEY`.

Quit the client completely and start it again. Other clients take the same command and arguments for a local (stdio) server.

## Approving and refusing

A change that needs approval does not happen yet. The assistant gets a number for the request and a link. **Approvals** in the top bar shows how many wait.

Open **Approvals**. Each request shows:

- who asked,
- **The assistant's words**, its own reason,
- what Kubehenge worked out: old and new values, everything touched, what is lost, and warnings.

Trust Kubehenge's list over the assistant's words. Then press **Approve** or **Refuse**. A delayed change has **Cancel** in place of **Refuse**. You can add a note, which the assistant can read.

- Some changes ask you to type a name first, as their normal page does.
- A change that needs a secret cannot be approved. Make it on its own page.
- A person signed in to the web interface approves, or a script with a Proxmox VE API token. The assistant's own key never can.
- An approved change runs once, with your rights.
- Before it runs, Kubehenge checks everything again. If what it would do or lose has changed, the request shows the new preview for you to approve.
- A request waits until it is decided, withdrawn or its assistant ends. Its age shows beside it.
- Several changes may wait for one cluster. They run one after another. An approved change for a busy cluster runs when the cluster is free.
- When the management cluster cannot be reached, an approved change keeps waiting and shows why.
- A refused change cannot be asked again for an hour. **Allow asking again** on its card lifts that.
- Each assistant can have 20 requests waiting.

You see your own assistants' requests, and requests for clusters you may change.

An assistant may also ask you to approve in its own window. That question belongs to the client and does not count as approval in Kubehenge.

## Stop an assistant

On the **Assistants** page:

| To stop | Press |
| --- | --- |
| One assistant | **Stop** in its row |
| All of yours | **Stop my assistants** |
| Everybody's, as an administrator | **Stop every assistant** |

Confirm with **Stop**. It acts at once. The assistant's key or sign-in stops working, and what waits or is delayed is cancelled. It stays in the list, off. **Start** switches it on again with the same key.

**Remove** takes it off the list for good. Kubehenge deletes its API token in Proxmox VE, at the latest when its owner next signs in.

If the interface is down, delete its API token in Proxmox VE, under **Datacenter**, **Permissions**, **API Tokens**. The token's name starts with `kubehenge-mcp-`, and its comment names the assistant.

For less than that:

- **Change** one of its switches to less. Turning one **Off** cancels what waits under it.
- Mark a cluster **Read only for assistants**.
- **Cancel** a delayed change in **Approvals**.

Stopping does not take back a kubeconfig the assistant already has. It does not interrupt a change already running, and it does not undo changes already made.

If an assistant may have your password, an API token, your admin kubeconfig, your signed-in browser or your command line, stopping it is not enough. To the server it is you. Change the password, delete the tokens and end your sessions in Proxmox VE. A kubeconfig it holds keeps working.

## What is recorded

**Administration**, **Activity** lists who connected, changed and stopped assistants, and who approved what. An approval names the assistant and the person it acts for. It keeps 90 days ([the activity log](architecture.md#activity)). What an assistant only reads is mostly not listed.

A change cut off by a restart shows **Unknown** and is never repeated. Check the cluster before you ask again. After a restart, a delayed change starts its 15 minutes again, with a new notice.

## When something does not work

| What you see | What to do |
| --- | --- |
| A certificate error | [Trust the CA](#company-and-private-certificates). Check that you use a name or address the certificate lists. |
| The client cannot reach the server | Open the appliance's address in a browser on the same computer. Web assistants cannot reach a private network. |
| `403` | Use the address the Assistants page shows. A reverse proxy has to pass the `Host` header on unchanged ([behind a reverse proxy](architecture.md#behind-a-reverse-proxy)). |
| No **Browser** choice, or **Set a public https address** | Set the [public address](upgrading.md#the-public-address), or use a key. |
| `401`, or sign-in asked again | The key is wrong, or the assistant has ended, was stopped or was removed. Check the Assistants page. |
| `503` | The appliance is upgrading, or Proxmox VE does not answer or its nodes disagree. Try again later. |
| **Upgrade the management cluster** | [Upgrade it](upgrading.md#the-management-cluster). |
| An action is missing | Its switch is off. Switch it on, then reconnect the client. |
| A change is refused at once | You lack the Proxmox VE right, the switch is off or the cluster is read only for assistants. The message says which. |
| A long job is refused | The assistant ends within hours. Move its **End date**. |
| **Restored from a backup. Check this list.** | The assistants and their settings are as they were in the backup. Stop or remove any you no longer want. |
| **Every assistant ended** | The appliance's record of them could not be read. Connect again. |

A failed change may have partly happened. Check the cluster's state before you try it again.

### Report a problem

If Kubehenge itself looks broken, the assistant asks you whether to report it. It gives you a link to a prefilled bug form. It never files anything by itself. Read the form before you send it. The link holds only an error code, versions, the action and the distribution.

Report a security fault [privately](https://github.com/kubehenge/kubehenge/security/advisories/new), not in a public issue.
