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

## Blueprint apply

Declarative server structure with a plan you approve before anything changes —
the successor to [chrysalis-blueprint](https://github.com/oti-adjei/chrysalis-blueprint),
which went straight to deleting with no dry run.

`plan_blueprint` diffs a config against reality; `apply_blueprint` carries it
out behind the usual gates. The first useful case is **adopting orphaned
channels into categories that were never created** — a real failure mode of the
original tool, and non-destructive, since moving a channel loses nothing.

Needs a `move_channel` tool (set `parent_id`), which does not exist yet.

## Bot invite URLs

chale cannot add another bot to a server — **no bot can.** Discord requires a
human with Manage Server to authorize the app through the OAuth2 browser flow;
there is no API for it, and `PUT /guilds/{id}/members/{id}` needs a *user*
access token and does not work for bots.

What is useful: a tool that builds the correct invite URL for a given
application ID and permission set, and prepares the server around it — create
the bot's role, position it, set up its channels. The click stays yours.

## Verify chale-watch against a live connection

The gateway bot is built and tested against stubs, and its Docker image is
verified to start and complete the MCP handshake, but it has never held a real
gateway connection. Until it has, DM conversation is unproven.

Also untested in anger: clean `SIGTERM` shutdown, which matters for
`Restart=always` under systemd.

## Smaller gaps

- `move_channel` — reparent a channel; prerequisite for blueprint apply
- Bulk message deletion (`POST /channels/{id}/messages/bulk-delete`)
- `edit_message`
- Channel permission overwrites — currently chale can create a channel but not
  restrict who sees it
- Rate-limit handling retries on 429 but does not pre-emptively pace a burst;
  a blueprint apply over 50 channels would be slow and noisy
