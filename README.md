# chale

A Discord bot exposed over the [Model Context Protocol](https://modelcontextprotocol.io).

*Chale* (chah-lay) is Ghanaian Pidgin for **friend / mate**. That's the job: a mate
who sits in your Discord server and does things when you ask.

Single static Go binary. **No dependencies** — standard library only, no
`discord.js`, no MCP SDK, no runtime to install.

## Not tied to any one client

chale speaks standard MCP, so anything MCP-capable can drive it: Claude Code,
Claude Desktop, Cursor, Zed, Continue, or your own code on an MCP SDK. Two
deliberate choices keep it that way:

- **Protocol versions are negotiated, not hardcoded.** chale supports
  `2024-11-05`, `2025-03-26` and `2025-06-18`, and echoes back whatever the
  client asks for when it recognises it. Clients pinned to older revisions keep
  working.
- **The request handler is transport-agnostic.** stdio is one driver over a pure
  `handle(request) → response` core; MCP's Streamable HTTP transport can be added
  without touching a single tool.

And it works with **no MCP client at all** — see [CLI mode](#cli-mode).

## Install

```sh
git clone https://github.com/oti-adjei/chale && cd chale
go build -o chale .
```

## Set up the Discord bot

1. Go to the [Developer Portal](https://discord.com/developers/applications) → **New Application**.
2. **Bot** tab → **Reset Token** → copy it. This is your `BOT_TOKEN`. Treat it like a password: anyone holding it can act as your bot.
3. Still on the **Bot** tab, enable **Server Members Intent** if you want `list_members` to work. (It's a privileged intent and off by default.)
4. **OAuth2 → URL Generator**: tick scope `bot`, then the permissions you actually want (see below). Open the generated URL and invite the bot.
5. Copy `.env.example` to `.env` and fill in `BOT_TOKEN` and `GUILD_ID`.

> Enable **Developer Mode** in Discord (Settings → Advanced) to right-click any
> server, channel or user and **Copy ID**.

### Permissions

Grant only what you need — this is the real security boundary, not chale's code.

| Want to | Permission |
|---|---|
| Read channels and history | View Channels, Read Message History |
| Post | Send Messages |
| Create/delete channels | Manage Channels |
| Create/assign roles | Manage Roles |
| Kick / ban | Kick Members, Ban Members |

**Role hierarchy is a hard ceiling.** Discord forbids a bot from touching any
role ranked above its own, whatever permissions it holds. Drag the bot's role
to the lowest position that still lets it do its job — that caps the blast
radius even if something goes wrong.

## Run it

```sh
chale serve     # MCP server over stdio
chale tools     # list tools
chale call ...  # invoke one tool directly
```

### MCP client configuration

Most clients take a JSON block like this. The key name varies — `mcpServers`
for Claude Desktop/Code and Cursor, `context_servers` for Zed — but the shape
is the same everywhere:

```json
{
  "mcpServers": {
    "chale": {
      "command": "/absolute/path/to/chale",
      "args": ["serve"],
      "env": {
        "BOT_TOKEN": "your-bot-token",
        "GUILD_ID": "your-server-id"
      }
    }
  }
}
```

Configuration can come from the real environment or a `.env` file in the working
directory instead. **Real environment variables always win**, so a deployment
needs no file at all.

## Which servers chale can touch

Discord already restricts a bot to servers it was **invited** to — it starts in
zero and cannot add itself. `CHALE_GUILDS` is the second, narrower fence, the
same idea as granting a token a subset of your repositories:

| `CHALE_GUILDS` | Reachable |
|---|---|
| unset | only the server in `GUILD_ID` — the safe default |
| `id1,id2` | only those servers (plus `GUILD_ID`) |
| `all` | every server the bot was invited to |

```sh
chale call list_servers   # what the bot is in, and which are allowlisted
```

A call against a server that isn't allowlisted is refused **before any request
leaves the process**, and the error names what is reachable and how to widen it.

## Dry run by default

Every mutating tool previews instead of acting. Nothing changes until the caller
passes `dry_run=false`:

```sh
$ chale call send_message channel_id=820144… content="rollback done"
DRY RUN — nothing was changed.

Would post to #deploys (820144…):

  rollback done

To apply this, re-issue the same call with dry_run=false.
```

Previews resolve **names, not just IDs** — `#deploys`, `@Moderator`, `kojo` — so a
wrong ID shows up before you act on it rather than after.

This is the default rather than an opt-in because a wrong single-shot write is
already visible to your members by the time you notice. Read-only tools are not
gated; previewing a read would be pointless.

Destructive tools need **both** gates: `dry_run=false` *and* `confirm=true`.

### CLI mode

Useful from a shell script, a cron job, or CI — no MCP client involved:

```sh
chale call list_servers
chale call list_channels
chale call read_messages channel_id=123456789012345678 limit=20

# previews by default
chale call send_message channel_id=123456789012345678 content="chale, I dey here"
# actually sends
chale call send_message channel_id=123456789012345678 content="chale, I dey here" dry_run=false

# destructive: both gates
chale call delete_channel channel_id=123456789012345678 confirm=true dry_run=false
```

## Tools

**Read:** `list_servers`, `get_server`, `list_channels`, `read_messages`, `list_roles`, `list_members`

**Write:** `send_message`, `create_channel`, `create_role`, `add_member_role`

**Destructive** — these require `dry_run=false` **and** `confirm=true`:
`remove_member_role`, `delete_channel`, `delete_message`, `kick_member`, `ban_member`

Everything under Write and Destructive previews by default.

## Safety

- **Nothing changes on the first call.** Mutating tools preview by default and
  require `dry_run=false` to apply.
- **Servers are allowlisted.** A call against an unlisted server is refused
  before it reaches the network.
- **Destructive operations need explicit confirmation.** `confirm=true` is a
  required schema field, so a model can't fire one off as an incidental side
  effect of a vague instruction. A refusal never reaches the network.
- **Mass pings are impossible.** `send_message` hardcodes
  `allowed_mentions.parse = ["users"]`, so no message chale sends can trigger
  `@everyone`, `@here`, or a role ping — regardless of what's in the text.
- **64-bit IDs stay exact.** Discord snowflakes exceed `float64`'s 53-bit
  mantissa, so arguments decode via `json.Number`. Without this, ID
  `1234567890123456789` arrives as `...800` and you act on the wrong object.
  There's a regression test.
- **The token is never logged**, and `.env` is gitignored.
- Discord's own permissions and role hierarchy remain the outer limit on
  anything chale can do.

## Status

`chale serve` works. `chale watch` — an always-on gateway bot for reacting to
events in real time (auto-replies, welcome messages, keyword watching) — is
stubbed but not built; it isn't worth running a 24/7 process with moderation
powers until there's a specific automation to justify it.

Planned: blueprint apply (declarative server structure, with a diff/plan step
before any change), ported from
[chrysalis-blueprint](https://github.com/oti-adjei/chrysalis-blueprint).

## Repository layout

```
.              Go module — the MCP server (standard library only)
web/           Vercel deployment: landing page + Discord slash commands
  api/           interaction endpoint (Go serverless function)
  internal/llm/  provider-agnostic chat client
```

`web/` is a separate Go module so the MCP server stays dependency-free; only
the web function pulls in the Anthropic SDK.

## Talking to chale in Discord

Beyond the MCP tools you drive yourself, chale answers slash commands in your
server **and in DMs**:

```
/chale ask message:how far?        works in a channel or a DM
/chale catchup                     summarises this channel's recent messages
```

This runs as a serverless function — Discord POSTs to it, so nothing runs when
idle. Setup:

1. Deploy `web/` (below) and copy the deployment URL.
2. Developer Portal -> your app -> **Interactions Endpoint URL** ->
   `https://<your-domain>/api/interactions`. Discord probes it with deliberately
   invalid signatures and refuses the URL unless they are rejected — chale
   returns 401 for those, so saving should succeed.
3. Set the environment variables from `web/.env.example` in the Vercel project.
4. Register the commands:

```sh
DISCORD_APP_ID=... BOT_TOKEN=... ./web/register-commands.sh
# add DISCORD_GUILD_ID=... to register instantly in one server while testing
```

### Choosing a model provider

chale is not tied to one vendor. `LLM_PROVIDER=openai` speaks the
`/chat/completions` shape used by OpenAI, z.ai, Groq, OpenRouter, DeepSeek,
Together, Mistral and local servers (Ollama, llama.cpp, LM Studio, vLLM) —
switching between them is a base URL, a key and a model name.
`LLM_PROVIDER=anthropic` uses the official Anthropic SDK.

> A ChatGPT Plus/Pro or Claude Pro subscription does **not** include API access.
> Those are separate products; you need an API key.

### What the chat bot can and cannot do

chale's bot token can reach channels that the person talking to it cannot. So:

- **In a DM there are no server-reading tools at all.** The system prompt tells
  the model it cannot see channels, and `catchup` refuses outright.
- **`catchup` only reads the channel it was invoked in**, where Discord has
  already established the asker can see it.

Widening either of those would make chale a privilege-escalation path: ask it
nicely in a DM, and it reads a channel you were never allowed to see.

Replies also hardcode `allowed_mentions.parse=["users"]`, so nothing chale says
can ping the whole server.

### Deploying

On Vercel, set the project's **Root Directory** to `web` and deploy — framework
preset *Other*, no build command. The page is static HTML with no build step;
`api/interactions.go` is picked up automatically as a Go function.
`web/vercel.json` carries the headers, the CSP and the function timeout.

```sh
cd web && vercel        # preview
cd web && vercel --prod # production
```

The Google Fonts hosts are allowlisted in the CSP; everything else the page
needs ships with it.

## Development

```sh
go test ./...
gofmt -l . && go vet ./...
```

## License

MIT
