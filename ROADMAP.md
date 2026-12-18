# Roadmap

Rough order of intent, not commitments. Open an issue if you want something
moved up.

## Homebrew tap

`brew install oti-adjei/tap/chale`.

Everything needed exists: releases are public, `.github/workflows/release.yml`
publishes tarballs with sha256 checksums for darwin/linux × arm64/amd64 on any
`v*` tag, and `Formula/chale.rb.template` is the formula. What remains is
creating `oti-adjei/homebrew-tap` and filling in the version and four checksums
— ideally automated, so a tag updates the tap by itself.

A plain `brew install chale` means homebrew-core, which has notability
requirements (stars, forks, watchers). A personal tap works identically for
anyone pointed at it, so it comes first.

## Model providers — what is deferred

Several providers with automatic fallback landed already. These did not:

**Manual switching.** `chale, use the big model` in a DM, or a `model:` option
on the slash command. Needs a way to express the choice, and somewhere to
remember it per conversation. Worth doing once there is a case of actually
wanting it rather than guessing which.

**Per-purpose routing.** A cheap fast model for plain chat, a stronger one when
tools are in play. The hooks exist — the agent already knows whether tools were
offered — but which split is right is a tuning decision that needs real usage
first.

**Per-profile limits.** `LLM_MAX_TOKENS` is global; a small local model and a
frontier one want different ceilings.

**Summarising instead of dropping.** When a thread is trimmed the oldest
exchange is simply gone — there is no summary of what was said. For long
sessions a short rolling summary would keep the thread coherent at a fraction
of the tokens.

**Showing what is remembered.** There is no way to ask chale what it is holding
for a conversation, or how close it is to the cap. `reset` clears it blindly.

**Token budget awareness.** A free tier of 8,000 tokens/minute is easy to
exceed: 18 tool schemas plus a channel listing nearly filled it in one request
before the listing was compacted. chale now honours a provider's retry-after
rather than failing, but it does not estimate its own request size, trim the
tool set to what a question plausibly needs, or warn that a configured model's
limits are tight for the tool surface.

**Health memory.** Fallback is stateless, so a dead first provider is retried on
every message, paying its latency each time. Remembering a recent failure for a
few minutes would skip it.

**Reporting which provider answered.** `Reply.Profile` carries it and the logs
show it, but nothing surfaces it in Discord. Useful when debugging why an
answer looked off.

## Blueprint apply

Declarative server structure with a plan you approve before anything changes —
the successor to [chrysalis-blueprint](https://github.com/oti-adjei/chrysalis-blueprint),
which went straight to deleting with no dry run.

`plan_blueprint` diffs a config against reality; `apply_blueprint` carries it
out behind the usual gates. The first useful case is **adopting orphaned
channels into categories that were never created** — a real failure mode of the
original tool, and non-destructive, since moving a channel loses nothing.

Needs a `move_channel` tool (set `parent_id`), which does not exist yet.
`move_role` landed in v0.1.1 and is the same shape.

## ~~Bot invite URLs~~ — done in v0.1.1

`bot_invite_url` builds the link for any application ID with named permissions;
`move_role` positions a role in the hierarchy. chale still cannot *add* a bot —
no bot can — but it can now produce the link and prepare the server around it.

## ~~Verify chale-watch against a live connection~~ — done

It connects: `connected as chale#0769 — 1 server(s)`, after bringing up the MCP
server and negotiating all 18 tools over stdio. Clean `SIGTERM` shutdown
verified too, which is what `Restart=always` depends on.

What remains unproven is a **conversation**: nobody has yet DMed it and had it
call a tool in reply. That is the one path the owner has to walk.

## Reliability

**Gateway health, not just process health.** discordgo reconnects on its own,
but a permanently failed connection leaves the process alive and silent —
`Restart=always` cannot see that. A watchdog that restarts when the gateway has
been down past a threshold would.

**The approval flow under failure.** The gates are tested for the happy path
and adversarially, but not against a provider timing out mid-approval, a tool
call retried after a network error, or a reply the model phrases ambiguously.
That matters more than any remaining megabyte in the image.

## Smaller gaps

- `move_channel` — reparent a channel; prerequisite for blueprint apply
- Audit log rotation — `audit.jsonl` grows without bound
- Asking chale about its own log in a DM, rather than only `chale audit`
- Validate an `application_id` passed to `bot_invite_url`; Discord serves the
  authorise page for a nonexistent app and only errors client-side, so a typo
  produces a link that looks fine and fails on click
- Bulk message deletion (`POST /channels/{id}/messages/bulk-delete`)
- `edit_message`
- Channel permission overwrites — currently chale can create a channel but not
  restrict who sees it
- Rate-limit handling retries on 429 but does not pre-emptively pace a burst;
  a blueprint apply over 50 channels would be slow and noisy
