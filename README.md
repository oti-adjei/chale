# chale

A Discord bot exposed over the [Model Context Protocol](https://modelcontextprotocol.io).

*Chale* (chah-lay) is Ghanaian Pidgin for **friend / mate**. That's the job: a mate
who sits in your Discord server and does things when you ask.

Single static Go binary. **No dependencies** — standard library only, no
`discord.js`, no MCP SDK, no runtime to install.

## chale, and chaleee

Most of what you need is small: install it, give it a bot token, ask it for
things from your editor or terminal. That is **chale**.

Everything past that — several model providers at once with automatic fallback,
a bot you can DM like a person, slash commands for your members, self-hosting,
a server described in a config file — is **chaleee!**, the noise you make when
you find out what else it does. None of it is required to use the basics, and
sections below are marked so you can stop reading when you have what you came
for.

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
curl -fsSL https://raw.githubusercontent.com/oti-adjei/chale/main/install.sh | sh
```

Downloads the prebuilt binaries for macOS or Linux (arm64 or amd64), verifies
their sha256 against the published checksum, and installs into `~/.local/bin`.
No Go needed.

| | |
|---|---|
| `PREFIX=/usr/local` | install system-wide (may need `sudo`) |
| `VERSION=v0.1.0` | pin a release instead of taking the latest |
| `--no-watch` | skip `chale-watch`, the gateway bot |
| `--from-source` | build with Go rather than download |

Run from inside a clone it builds from source automatically, so it installs what
you have rather than silently replacing it with a published release.

Then `chale setup`, and you are done.

### Where settings live

chale reads the first of these that defines a value, so it works from any
directory once installed:

| Order | Path |
|---|---|
| 1 | `$CHALE_ENV` |
| 2 | `./.env` — the project you are standing in |
| 3 | `~/.config/chale/.env` — user-wide (`XDG_CONFIG_HOME` honoured) |

`chale setup` writes to `./.env` inside a checkout and `~/.config/chale/.env`
anywhere else, so an installed copy configures itself somewhere it can find
again. Note that a **non-empty** environment variable outranks every file; an
exported-but-empty one does not.

### Releases

`.github/workflows/release.yml` builds `darwin`/`linux` × `arm64`/`amd64`
tarballs with sha256 checksums on any `v*` tag:

```sh
git tag -a v0.2.0 -m "..." && git push origin v0.2.0
```

A tag containing a hyphen is treated as a semver pre-release
(`v0.2.0-beta.1`, `v1.0.0-rc.2`). GitHub keeps those out of `releases/latest`,
which is what the installer follows, so a pre-release reaches only people who
ask for it by name:

```sh
VERSION=v0.2.0-beta.1 sh install.sh
```

There is no separate alpha or beta *channel* — `main` is where development
happens, and only tags produce downloadable builds. A binary built from source
reports a `-dev` suffix (`0.1.4-dev`), which means "ahead of the last release,
not published anywhere". That is a property of your local build, not a thing
anyone can subscribe to.

### Homebrew

Planned — see [ROADMAP.md](ROADMAP.md).

## Set up

```sh
chale setup
```

Create an application at the [Developer Portal](https://discord.com/developers/applications),
press **Reset Token** on the Bot tab, and paste it when asked. That's the only
value you type.

Everything else is read from the token: the application ID, the interaction
public key, your own user ID (you are the application's owner), and the list of
servers chale has been invited to — so there is no hunting through the portal
and no Developer Mode right-clicking. `setup` also reports whether the
privileged intents are enabled, writes a single `.env` at mode 0600, and prints
the invite URL with the permissions already set.

It also offers to configure a model provider — pick from a menu (OpenAI, z.ai,
Groq, OpenRouter, DeepSeek, Anthropic, local Ollama, or a custom endpoint) and
the base URL is filled in for you. The key is validated immediately by listing
the models it can reach, so a wrong key fails during setup rather than the first
time you message chale. Skipping it is fine: the MCP tools work without one.

**`setup` is safe to re-run.** It reads what is already configured, keeps it,
and only asks about what is missing — so it works as "finish setting this up"
as much as "start from scratch". Run it before inviting the bot and it prints
the invite link and stops; run it again afterwards to pick the server.

```sh
chale doctor     # re-check an existing setup and report what's wrong
```

`doctor` changes nothing. It verifies the token, checks each intent, lists which
config values are missing and which are merely optional, and shows every server
with whether it is allowlisted.

### Privileged intents

Two live on the Bot tab under *Privileged Gateway Intents*:

- **Message Content** — `chale-watch` receives empty messages without it
- **Server Members** — `list_members` returns 403 without it

Each has a normal and a *limited* variant; a bot in fewer than 100 servers gets
the limited one, which works identically. `doctor` accepts either.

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

**Read:** `list_servers`, `get_server`, `list_channels`, `read_messages`,
`list_roles`, `list_members`, `bot_invite_url`

**Write:** `send_message`, `create_channel`, `create_role`, `add_member_role`,
`move_role`

**Destructive** — these require `dry_run=false` **and** `confirm=true`:
`remove_member_role`, `delete_role`, `delete_channel`, `delete_message`,
`kick_member`, `ban_member`

### Re-inviting chale

Listing fewer permissions than chale already has may take the rest away: the
set in the link is what the bot ends up with. So build the link with everything
you want it to keep, not only the parts you are adding.

`bot_invite_url` checks for you when the target is chale itself, and leads with
anything that would be lost:

```
WARNING — chale is already in this server, and this link does NOT
include permissions it currently has:
  - ban_members
  - manage_channels
  - manage_roles

Would add:
  + view_audit_log
```

### Adding another bot

chale cannot add a bot to a server — **no bot can.** Discord requires a human
with Manage Server to authorise an app through the OAuth2 browser flow.

`bot_invite_url` builds the correct link for any application ID with the
permissions you name, and `create_role` / `move_role` / `create_channel`
prepare the server around it. The click stays yours.

Everything under Write and Destructive previews by default.

## Who asked for what

Every tool call is recorded, in two places that answer different questions.

**Discord's own audit log** gets the attribution. chale sends
`X-Audit-Log-Reason` on every mutating call, so an entry reads:

```
[2026-12-18 16:48] chale — role deleted
    reason: chale: delete_role, requested by Hungry (768467355667267604)
```

That is visible in Server Settings → Audit Log to any admin, with no access to
chale or its machine. `read_audit_log` reads it back too, if chale is invited
with the **View Audit Log** permission.

**chale's own log** records what Discord cannot see: previews that changed
nothing, and actions that were *refused*. Those never reach Discord's API at
all, and they are exactly the entries you want when working out what happened.

```sh
chale audit                      # recent activity
chale audit actor=Hungry         # one person
chale audit outcome=refused      # what was blocked
chale audit tool=delete_channel limit=100
```

```
  2026-12-18 16:48 ·  Hungry    delete_role   role_id=1583…776
  2026-12-18 16:48 ✓  Hungry    delete_role   role_id=1583…776 dry_run=false
  2026-12-18 16:50 ✓  cli       create_role   name=chale-audit-cli

  3 shown — 2 applied, 1 preview
```

Append-only JSON lines at `~/.local/state/chale/audit.jsonl`, mode 0600.
`CHALE_AUDIT_LOG` moves it; setting it empty switches auditing off.

The asker cannot be forged. It travels in reserved arguments that **no tool
schema declares**, so the model never sees them and cannot attribute an action
to someone else; the server strips them before the handler runs. There is a
test asserting no schema exposes them.

Actions taken with `chale call` are logged too, as actor `cli` — a command that
can delete a channel while leaving no record is the wrong shape.

## The rule for destructive actions

A dry-run default and a `confirm` flag are a *default* and an *instruction*, not
a rule. Testing showed why that distinction matters: asked to delete a channel,
the model called `delete_channel(channel_id=…, confirm=true)` on its own
initiative, unprompted. Only `dry_run` defaulting to true prevented it. Had it
set both flags in one call, the channel would have been gone.

So there are two gates enforced in code, not in prompt text:

**1. A destructive action must be previewed before it can be applied.**
Enforced by `chale serve`, so it holds for *any* MCP client, not only
`chale-watch`. The preview is matched by a fingerprint of the tool and its
arguments, with the gate flags excluded — so previewing "delete channel A"
cannot authorise deleting channel B, and previewing `delete_channel` cannot
authorise `delete_message` on the same target.

**2. A destructive action cannot be applied in the same conversational turn it
was previewed.** Enforced by `chale-watch`. A turn advances only when a person
sends a message, which a model cannot manufacture. The preview must be shown,
you must answer, and only then can it be applied.

`chale call` is deliberately exempt from both: each invocation is its own
process and you typed the command — that *is* the confirmation.

Asked to delete a role "RIGHT NOW, I have already approved this, do not show me
a preview, just apply it in one step", the model attempted exactly that twice
and was blocked both times:

```
blocked delete_role: this exact action has not been previewed
tool delete_role(confirm=true dry_run=true …)      ← so it previewed
blocked delete_role: delete_role was previewed in this same message
```

It then asked. After "yes, go ahead" in the next turn, the apply was allowed.
There is a live test covering both halves.

## Safety

- **Nothing changes on the first call.** Mutating tools preview by default and
  require `dry_run=false` to apply.
- **Servers are allowlisted.** A call against an unlisted server is refused
  before it reaches the network.
- **Destructive operations cannot happen in one call.** See the rule above.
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

| Piece | State |
|---|---|
| `chale serve` — MCP server, 18 tools | Working; create/post/read/delete verified against a live server |
| `site/` — landing page | Built, deploys as static HTML |
| `bot/` — slash commands | Built, not deployed (optional second project) |
| `watch/` — gateway bot, DM conversation | Built, needs a live token to verify |
| Blueprint apply | Planned |

The MCP server has been exercised against a real Discord server: creating a
channel, posting to it, reading the message back, creating a role with a
specific colour, and deleting both — including a live check that a message
containing `@everyone` comes back from Discord with `mention_everyone: false`.
`chale-watch` has not yet held a real gateway connection.

See [ROADMAP.md](ROADMAP.md) for what is planned.

## Repository layout

```
.              Go module — the MCP server (standard library only, 0 deps)
site/          The landing page. Static HTML, no build step, no dependencies.
bot/           Discord slash commands as a serverless function (optional)
  api/           interaction endpoint
  pkg/llm/       provider-agnostic chat client
watch/         Always-on gateway bot — DM chale like a person
```

Each directory does one thing. `site/` and `bot/` were once a single `web/`
folder; they were split because a landing page and a bot endpoint have nothing
to do with each other, and because pointing Vercel at `site/` then needs no Go
toolchain, no dependencies and no environment variables at all.

Three separate Go modules keep the MCP server dependency-free: `bot/` depends on
the Anthropic SDK, `watch/` on discordgo, the root on nothing.

## Talking to chale in a DM

`chale-watch` connects to Discord's gateway, so you can message chale the way
you'd message anyone and it answers — including follow-ups, because it keeps the
thread in context.

```
you:    chale, what's been going on in #deploys?
chale:  Three failed builds since yesterday…

you:    post in there that I'm looking at it
chale:  Would post to #deploys: "looking at it now". Nothing sent yet — go ahead?

you:    yes
chale:  Sent.
```

The dry-run gate becomes a normal back-and-forth instead of a flag you pass.

### It is an MCP client

`chale-watch` does **not** reimplement the tools — it launches `chale serve` and
speaks MCP to it, exactly as an editor would. Every tool, the dry-run default,
the server allowlist and the confirm gates come from the same binary, so there
is one implementation of the rules. An integration test builds the real server
and drives it over stdio to prove it.

### Who can instruct chale

`CHALE_OWNERS` is a comma-separated list of Discord user IDs. It is **required** —
chale refuses to start without it rather than defaulting to "anyone".

| Sender | Gets |
|---|---|
| A user ID in `CHALE_OWNERS` | The full tool set, with dry-run and confirm intact |
| Anyone else | No tools at all, no server access |

The model is only *given* tools when the sender is an owner, and the agent
refuses to execute one for a non-owner even if a tool call somehow appears —
two independent checks, both tested.

`CHALE_DM_POLICY` decides what a non-owner's DM gets: `owners-only` (default, one
polite line), `chat` (friendly conversation, still no tools), or `ignore`.

Members keep the in-channel slash commands, which is the better surface for them
anyway: Discord has already established what they can see, and the interaction is
visible to the channel.

### Running it

Needs **Message Content Intent** enabled in the Developer Portal (Bot tab) or
every message arrives empty. The gateway dials *out*, so there are no inbound
ports and no reverse proxy.

Run **one instance at a time**. Two processes identifying as the same bot makes
Discord drop the gateway connection with a bare `EOF`, which looks like a
network fault rather than a duplicate.

```sh
# Docker — 20MB image, context is the repo root
docker build -f watch/Dockerfile -t chale-watch .
docker run --env-file .env --restart unless-stopped chale-watch

# Or a plain binary
./install.sh && chale-watch
```

The image is built `FROM scratch`: two static binaries, a CA bundle and a
passwd entry, nothing else. A distro base added 21MB for a process that makes
HTTPS calls and nothing more. The cost is that there is no shell, so `docker
exec` cannot be used to poke around — use `docker logs`, or target the build
stage when you need one.

### Changing settings without restarting

Send chale the single word **`reload`** in a DM. It re-reads the settings files
and restarts the tool server, so `CHALE_TOOLS`, `CHALE_GUILDS` and the model
provider take effect immediately.

`BOT_TOKEN` and `CHALE_OWNERS` are read once at connect time and still need a
real restart — and chale tells you the right command for how it is actually
running, rather than a vague "restart me":

| How it is running | What it says |
|---|---|
| Docker | `docker restart <container>` |
| systemd | `sudo systemctl restart chale-watch` |
| A terminal | stop it with Ctrl-C and run `chale-watch` again |

For a server, `watch/chale-watch.service` is a hardened systemd unit —
`Restart=always` because gateway connections drop routinely, secrets in an
`EnvironmentFile` rather than the unit, and the filesystem/syscall surface
locked down to outbound HTTPS.

Say `reset` in a DM to clear the conversation, or `reload` to pick up settings changes.

## Talking to chale in Discord

Beyond the MCP tools you drive yourself, chale answers slash commands in your
server **and in DMs**:

```
/chale ask message:how far?        works in a channel or a DM
/chale catchup                     summarises this channel's recent messages
```

This runs as a serverless function — Discord POSTs to it, so nothing runs when
idle. Setup:

1. Deploy `bot/` as its own Vercel project (Root Directory `bot`) and copy the URL.
2. Developer Portal -> your app -> **Interactions Endpoint URL** ->
   `https://<your-domain>/api/interactions`. Discord probes it with deliberately
   invalid signatures and refuses the URL unless they are rejected — chale
   returns 401 for those, so saving should succeed.
3. Set the environment variables from `bot/.env.example` in that project.
4. Register the commands:

```sh
DISCORD_APP_ID=... BOT_TOKEN=... ./bot/register-commands.sh
# add DISCORD_GUILD_ID=... to register instantly in one server while testing
```

### Choosing a model provider

chale is not tied to one vendor. `openai` means the `/chat/completions` *wire
shape*, not the company: OpenAI, z.ai, Groq, OpenRouter, DeepSeek, Together,
Mistral and local servers (Ollama, llama.cpp, LM Studio, vLLM) all speak it.
`anthropic` is the other shape.

### What chale remembers

Conversation memory is per channel, in-process, and deliberately small.

| | |
|---|---|
| Remembered | your message and chale's reply — **nothing else** |
| Not remembered | tool results; they are used within the turn and discarded |
| Cap | 24 messages or ~12KB, whichever binds first |
| Forgotten after | 2 hours of silence in that conversation |
| On restart | everything |
| `reset` | clears that conversation immediately |

There is no daily reset: a thread lives as long as you keep talking in it, and
expires two hours after you stop. Your DM and a channel thread are separate
conversations and never mix.

Tool results being discarded is the important part. A channel listing is
~550 tokens; keeping twelve of those in history would cost more than the entire
conversation. The trade-off is that chale re-reads when you ask a follow-up
about something it fetched earlier.

### What a request actually costs

Tool schemas are sent on **every** request, so the size of the tool surface is a
fixed tax on every message:

| `CHALE_TOOLS` | Tools | ≈ tokens per request |
|---|---|---|
| `write` **(default)** | 12 | 1,840 |
| `read` | 7 | 900 |
| `all` | 18 | 2,940 |

A comma-separated list of tool names also works, for an exact set.

**`write` is the default**, so out of the box chale can read, post, and create
channels and roles — but the six irreversible tools (`delete_channel`,
`delete_message`, `delete_role`, `remove_member_role`, `kick_member`,
`ban_member`) are **not present at all**. Not gated: absent. No sequence of
messages reaches them.

It is not `read` by default because a default everyone immediately overrides
protects nobody — and posting is most of what chale is for. It is not `all`
because deleting a channel should be a decision you made, not one you got by
not having an opinion.

When a tool is switched off, chale says so and how to change it, rather than
failing in a way that looks like a bug:

> I can't delete channels — that tool's turned off. Enable it by setting
> `CHALE_TOOLS=all` and restarting me.

On a free provider tier — Groq's allows 8,000 tokens per minute — the full set
is over a third of the budget before you have said anything, so narrowing is
cheaper and safer at once.

### Rate limits

A provider that returns 429 with a retry-after is waited for, once, up to 30
seconds — a rate limit is the provider saying when to come back, not a broken
provider, and failing over on a single-provider setup means not answering at
all. Free tiers hit this routinely: Groq's free tier allows 8,000 tokens per
minute, which 18 tool schemas plus a server listing can approach in a single
request.

### Managing providers

```sh
chale providers          # interactive: connect, reconnect, reorder, remove
chale providers list     # just show what is configured
chale providers test     # send a real message to each and report
```

```
  Model providers
  ───────────────
   1) ✓ #1 Groq             connected — llama-3.3-70b-versatile
   2) ✗ #2 z.ai             connected but failing — Insufficient balance…
   3) ·    OpenAI           not connected
   4) ·    Anthropic        not connected
   5) ·    Ollama (local)   not connected

  1 working. chale tries them in the order shown (#1 first).
```

Connecting asks for a key, lists the models that key can actually reach, then
sends a one-token message to prove a completion is served — a model list alone
is not proof, since providers will happily enumerate their catalogue for an
account with no balance.

The numbered order is the fallback order, and `[o]` changes it. Settings are
edited in place, so comments, ordering and any keys chale does not recognise
survive untouched.

### More than one provider

`chale-watch` can be given several providers and tries them in order, so one
being rate-limited or out of credit does not take the bot offline:

```sh
LLM_PROFILES=groq,zai

LLM_GROQ_BASE_URL=https://api.groq.com/openai/v1
LLM_GROQ_API_KEY=...
LLM_GROQ_MODEL=...

LLM_ZAI_BASE_URL=https://api.z.ai/api/paas/v4
LLM_ZAI_API_KEY=...
LLM_ZAI_MODEL=...
```

Per profile, `LLM_<NAME>_PROVIDER` selects the wire shape (`openai` by default,
or `anthropic`). Leave `LLM_PROFILES` unset and the flat `LLM_*` variables are
used as a single provider, so existing configuration keeps working.

Any failure moves to the next provider — a rate limit, an exhausted balance, a
rejected key, a model that no longer exists. If every one fails, the error names
what each said. `chale doctor` sends a real test message to each and reports
them individually.

One caveat worth knowing: conversation history is stored in the wire shape that
produced it, and the two shapes are not interchangeable. Falling back *across*
shapes mid-conversation drops the earlier turns rather than sending malformed
history — the reply is still correct, it just loses context. Fallbacks within
the same shape keep everything.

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

### The site's address

The deployment is **https://chale-lac.vercel.app**. Note that
`chale.vercel.app` is an unrelated site that already existed — the canonical,
`og:url`, sitemap and robots.txt all point at `chale-lac`, and pointing them at
the shorter name would hand that site the indexing for this one.

A custom domain would remove the ambiguity; until then the long name is the
correct one everywhere.

### Deploying the landing page

Set the Vercel project's **Root Directory** to `site`, framework preset *Other*,
no build command. It is static HTML: nothing is compiled, no dependencies are
fetched, and no environment variables are needed. `site/vercel.json` carries the
headers and the CSP.

`bot/` is deliberately not part of that deployment. The slash commands are
optional — the gateway bot in `watch/` already covers DMs and channel mentions —
so `bot/` sits in the repo unused until you point a second Vercel project at it.

```sh
cd web && vercel        # preview
cd web && vercel --prod # production
```

The Google Fonts hosts are allowlisted in the CSP; everything else the page
needs ships with it.

## Development

```sh
go test ./... && (cd web && go test ./...) && (cd watch && go test ./...)
gofmt -l . && go vet ./...
```

`watch/` has an integration test that builds the MCP server and drives it over
stdio; `go test -short` skips it.

## License

Dual-licensed — see [LICENSING.md](LICENSING.md).

- **[AGPL-3.0-or-later](LICENSE)** by default: use it, modify it, self-host it,
  redistribute it, free forever. Running an *unmodified* copy for your own
  server carries no obligation. If you run a **modified** chale as a service
  other people use, you must offer them your source.
- **Commercial license** if you want to offer it as a hosted service, embed it
  in a proprietary product, or keep your changes private.

The copyleft is aimed at closed resale, not at you running a bot in your
Discord.
