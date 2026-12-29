# AI assistants

An AI assistant can read your clusters and change them through Kubehenge, over the Model Context Protocol (MCP). Each one acts for one person and never has more rights than that person has in Proxmox VE. Switches limit it further.

What it reads goes to the company or computer that runs its model. To stop one at once, open **Assistants** and press **Stop** ([stop an assistant](#stop-an-assistant)).

## Connect in two minutes

This suits an assistant that can run commands on your computer.

1. Sign in to Kubehenge, open **Assistants** and choose **Connect an assistant**.
2. Copy the prompt and paste it into your assistant's chat.
3. The assistant downloads [`kubehenge`](releasing.md#the-command-line-for-your-computer), checks it and runs `kubehenge mcp connect`. Open the link it gives you, sign in and press **Connect**.
4. Restart the assistant if it says so.

On the page that opens, **Ask me first** and **Wait 15 minutes, with Cancel** are chosen already. Press **Connect** only if you started this just now, because Kubehenge cannot check which program asks. **Answer goes to** should say **This computer**.

Browser sign-in needs the appliance's [public address](upgrading.md#the-public-address). Without one, [use a key](#with-a-key).

**Claude Desktop:** install the `.mcpb` file from the [releases page](https://github.com/kubehenge/kubehenge/releases), give it the appliance's address, then ask it to connect.

**claude.ai, ChatGPT and Cursor on the web:** add `https://kubehenge.example.org/mcp` as a connector. They connect from their maker's servers, so the address and its certificate must be public.

## Decide what it may do

| Category | What is in it |
| --- | --- |
| Read | See clusters, health, history, backups, templates, capacity and the appliance. Plan a change without making it. |
| Logs | Read the logs of pods, backups and restores, and a machine's boot log. |
| Secrets | Get a cluster's kubeconfig or talosconfig, and links to secret files. |
| Upkeep | Pause, cordon, silence alerts, defragment etcd, test notifications. |
| Backup | Back up a cluster, take etcd snapshots. |
| Scale, Create, Upgrade | Add nodes. Create clusters. Upgrade them and continue a held upgrade. |
| Settings, Machines | Change settings that lose nothing and widen no trust. Remove, reboot and replace machines. |
| Data loss | Delete clusters and backups, restore, recover a control plane, remove the management cluster, change settings that lose data. |
| Security | Change what can run code, weaken a guard or send data somewhere new. |
| Appliance | Upgrade or back up the appliance, change the management cluster or the appliance's certificate, build, roll out and delete templates. |

Read, Logs and Secrets are **Off** or **On**. The rest are **Off**, **Ask me** or **Allowed**.

| | Look only | Ask me first (recommended) | Routine on its own | Full control |
| --- | --- | --- | --- | --- |
| Read, Logs | On | On | On | On |
| Secrets | Off | Off | Off | Off |
| Upkeep, Backup | Off | Ask me | Allowed | Allowed |
| Scale, Create, Upgrade, Settings, Machines | Off | Ask me | Ask me | Allowed |
| Data loss, Security, Appliance | Off | Ask me | Ask me | Allowed |

A category's name opens it to set single switches. **Change** in an assistant's row does this later. An administrator can tick **Everyone's assistants ask first**.

### What it can break

- **Full control** changes and deletes clusters without asking you. An assistant can misunderstand you, make things up or follow instructions hidden in logs. Deleted data may not come back, and you remain responsible. We strongly recommend that you do not use it.
- **Secrets** hands over a kubeconfig or talosconfig. With it the assistant can do anything in the cluster, past every switch. It keeps working after you stop or remove the assistant, until its certificate expires.
- **Logs** can hold passwords, and instructions planted for an assistant. Kubehenge redacts what it recognises and can miss things.
- An assistant that holds your password, API token, admin kubeconfig, signed-in browser or `kubehenge login` acts as you. With a shell and a saved `kubehenge login`, it can approve its own requests.

### When it deletes something

This applies to **Allowed** changes that lose a cluster, machine, volume, backup or snapshot, or reduce a backup setting. Replacing one worker does not count.

| Choice | What happens |
| --- | --- |
| At once | The change runs. |
| Wait 15 minutes, with Cancel (recommended) | It shows in **Approvals** with **Cancel**. Every notification target gets a link there. |
| Ask me | It waits for your approval. |

A backup you asked for is taken before the change runs. If it fails, the change waits for your approval. An allowed change also waits when it needs a secret, or when an upgrade check found something nobody accepted, or when it switches CIS hardening off.

### Keep one cluster read-only

On the cluster's page, under **Assistants**, tick **Read only for assistants**. An assistant's change to it is then not made, and the assistant may ask you to lift read-only. A template roll-out or other Appliance change waits for your approval instead. Reading still follows its switches. This needs `VM.Allocate` on the cluster's pool. Lifting it needs a sign-in in the web interface.

### What it asks you

A missing decision becomes a question in the chat, for example:

- Back up first, before a cluster is deleted or restored?
- Delete the last backup, or make a new one first?
- Which pool and how many nodes? Which version?
- Upgrade checks found something. Accept it?
- This action is switched off. Allow it?

A yes to the last one only makes a request to change the switch. You approve it in the web interface or with `kubehenge approve`. The same goes for lifting read-only and for making or deleting an API token, which is shown once to whoever approves. The token has all your rights, which the request says, unless the assistant asks for one without them. No assistant can approve a request, sign in, create, stop or remove an assistant, or open Headlamp or a console. A person enters passwords and keys. An assistant can set up, change and switch off the management cluster's etcd backups, using a backup target's stored key. A key of their own and the state passphrase you enter yourself. Support bundles and etcd snapshots reach it only as a link to the page that downloads them.

## Approving and refusing

A change that needs approval does not run yet. The assistant gets a link to the request. Open it, or **Approvals** in the top bar. The link in a notification works on a phone that reaches Kubehenge.

A request shows who asked, the assistant's reason and answers, and what Kubehenge worked out: changes, losses and warnings. Trust that list over the assistant's words. Enter any secret there, type the name where asked, then **Approve** or **Refuse**.

From a terminal, after `kubehenge login`:

```sh
kubehenge approve 4f2c
kubehenge approve 4f2c --refuse --note "Not before Friday"
```

A script with a Proxmox VE API token can approve too, including raising a switch and lifting read-only, with the rights the web interface asks for. The assistant's own key cannot approve. Proxmox VE does not let an API token make or delete API tokens, so sign in with your password or realm to approve those.

An approved change runs once, with your rights. Kubehenge checks it again first, and asks again if its effect changed. An approved change that still waits, for its backup or a busy cluster, can be cancelled on its card. A refused change is blocked for an hour, unless you tell the assistant to ask again. Each assistant can have 20 requests waiting. A yes in the assistant's own window is not an approval.

## Without a browser, or behind a proxy

`kubehenge mcp` runs on your computer and forwards to the appliance. It never skips the certificate check.

```sh
kubehenge mcp connect https://kubehenge.example.org --client "My assistant"
kubehenge mcp https://kubehenge.example.org --client "My assistant"
```

Run the first once and open its link. Give your client the second as a local (stdio) server. Keep `--client` the same: the sign-in is saved under it, in `kubehenge/assistants.json` in your user configuration folder.

The prompt you copy from **Assistants** carries the certificate's fingerprint as `--fingerprint`, so nothing is asked. Without it, an assistant on a computer that does not trust the certificate shows the fingerprint and asks whether to trust it. Nothing goes into a trust store. If the sign-in meets another certificate, it asks whether a reverse proxy is in front, and adds `--behind-proxy` after your yes.

### With a key

Make an API key on the **Assistants** page instead. The key shows once. Save it in a file only you can read, then add:

```sh
kubehenge mcp https://kubehenge.example.org --key-file /home/alice/.kubehenge-key
```

Without `--key-file`, the key comes from `KUBEHENGE_ASSISTANT_KEY`. `--ca` names a CA file, `--fingerprint` pins the certificate or its CA.

### Connect a client by address

A client can also speak to `/mcp` itself. Its computer must [trust the CA](upgrading.md#trusting-a-ca). For a key, set `KUBEHENGE_KEY` with `read -rs KUBEHENGE_KEY && export KUBEHENGE_KEY`, or in PowerShell `$env:KUBEHENGE_KEY = Read-Host -MaskInput`.

Here `<url>` is `https://kubehenge.example.org/mcp`.

| Client | Browser sign-in | With a key | CA, if the trust store is not enough |
| --- | --- | --- | --- |
| [Claude Code](https://code.claude.com/docs/en/mcp) | `claude mcp add --transport http --scope user kubehenge <url>`, then `claude mcp login kubehenge` | Add `--header "Authorization: Bearer $KUBEHENGE_KEY"` | `NODE_EXTRA_CA_CERTS` |
| [Codex](https://learn.chatgpt.com/docs/extend/mcp) | `codex mcp add kubehenge --url <url>`, then `codex mcp login kubehenge` | Add `--bearer-token-env-var KUBEHENGE_KEY` | `CODEX_CA_CERTIFICATE` |
| [Cursor](https://cursor.com/docs/mcp) | `url` in `~/.cursor/mcp.json` | Add `headers` with `Bearer ${env:KUBEHENGE_KEY}` | Use `kubehenge mcp` |
| [Gemini CLI](https://github.com/google-gemini/gemini-cli/blob/main/docs/tools/mcp-server.md) | `httpUrl` in `~/.gemini/settings.json`, `"oauth": {"allowPrivateNetwork": true}` for a private address, then `/mcp auth kubehenge` | `gemini mcp add --transport http --scope user --header "Authorization: Bearer $KUBEHENGE_KEY" kubehenge <url>` | `NODE_USE_SYSTEM_CA=1` |
| [VS Code](https://code.visualstudio.com/docs/agents/reference/mcp-configuration) | **MCP Servers**, add an HTTP server, **Authenticate** | `headers` with `Bearer ${KUBEHENGE_KEY}` in `~/.copilot/mcp-config.json` | Use `kubehenge mcp` |

## Stop an assistant

| To stop | On **Assistants**, press |
| --- | --- |
| One assistant | **Stop** in its row |
| All of yours | **Stop my assistants** |
| Everybody's, as an administrator | **Stop every assistant** |

It acts at once: the key or sign-in stops working, and what waits or is delayed is cancelled. **Start** switches it on again. **Remove** deletes it, and its API token at the latest when its owner next signs in. A change already running goes on, and nothing already done is undone. A kubeconfig it holds keeps working. On the command line, `kubehenge mcp remove NAME` does what **Remove** does.

If the interface is down, delete its token in Proxmox VE under **Datacenter**, **Permissions**, **API Tokens**. The name starts with `kubehenge-mcp-`.

If it may hold your password, token or session, change the password, delete the tokens and end your sessions in Proxmox VE.

An assistant has no end date unless you pick one with **End date**. **New key** replaces a key and keeps its switches. **Administration**, **Activity** lists connections, changes and approvals for [90 days](architecture.md#activity).

## When a connection stops working

| What you see | What to do |
| --- | --- |
| "This is not the certificate you trusted" | A reinstall, a new certificate on a proxy, a renewal the appliance cannot prove, or someone in between. Say stop if you do not know why. A yes uses the saved sign-in with the new certificate. An ordinary renewal asks nothing. |
| `401`, or "the connection to Kubehenge has ended" | The assistant was stopped, removed or past its end date, or the key is wrong. Check **Assistants**, then sign in again. |
| `403` | Use the address the **Assistants** page shows. A proxy must pass the `Host` header on ([details](architecture.md#behind-a-reverse-proxy)). |
| **Set a public https address** | Set the [public address](upgrading.md#the-public-address), or use a key. |
| "too old for a sign-in in the browser" | Upgrade the appliance, or use a key. |
| A certificate error | [Trust the CA](upgrading.md#trusting-a-ca), and use a name the certificate lists. Never switch checks off. |
| Cannot reach the server | Open the address in a browser on the same computer. Web assistants cannot reach a private network. |
| `503` | The appliance is upgrading, or Proxmox VE does not answer. Try again later. |
| **Restored from a backup. Check this list.** | Remove any assistant you no longer want. |
| **Every assistant ended** | Their record could not be read. Connect again. |

A failed change may have partly happened, and a restart shows a cut-off change as **Unknown**. Check the cluster before you ask again. Keep `libpve-access-control` at 9.2.1 or newer: **Assistants** names any node with an older one.

## Report a problem

Ask your assistant to report it. It gives you a link to a prefilled form and files nothing itself. Names, addresses and secrets are removed, but read the form before you send it. Report a security fault [privately](https://github.com/kubehenge/kubehenge/security/advisories/new).
