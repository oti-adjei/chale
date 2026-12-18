#!/usr/bin/env bash
# Registers chale's slash commands with Discord. Run once, and again whenever
# the command shape changes. Global commands can take up to an hour to appear;
# set DISCORD_GUILD_ID to register instantly in one server while testing.
set -euo pipefail

: "${DISCORD_APP_ID:?set DISCORD_APP_ID}"
: "${BOT_TOKEN:?set BOT_TOKEN}"

# contexts: 0 = server, 1 = bot DM, 2 = private channel.
# Including 1 and 2 is what lets people DM chale.
read -r -d '' PAYLOAD <<'JSON' || true
{
  "name": "chale",
  "description": "Talk to chale",
  "type": 1,
  "contexts": [0, 1, 2],
  "integration_types": [0, 1],
  "options": [
    {
      "name": "ask",
      "description": "Ask chale anything",
      "type": 1,
      "options": [
        { "name": "message", "description": "What do you want to ask?", "type": 3, "required": true }
      ]
    },
    {
      "name": "catchup",
      "description": "Summarise what has been said in this channel recently",
      "type": 1,
      "options": []
    }
  ]
}
JSON

if [[ -n "${DISCORD_GUILD_ID:-}" ]]; then
  URL="https://discord.com/api/v10/applications/${DISCORD_APP_ID}/guilds/${DISCORD_GUILD_ID}/commands"
  echo "Registering to guild ${DISCORD_GUILD_ID} (appears immediately)…"
else
  URL="https://discord.com/api/v10/applications/${DISCORD_APP_ID}/commands"
  echo "Registering globally (can take up to an hour to appear)…"
fi

curl -sS -X POST "$URL" \
  -H "Authorization: Bot ${BOT_TOKEN}" \
  -H "Content-Type: application/json" \
  -d "$PAYLOAD" | sed -e 's/^/  /'
echo
echo "Done."
