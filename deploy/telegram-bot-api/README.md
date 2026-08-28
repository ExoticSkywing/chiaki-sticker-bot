# Shared Telegram Local Bot API

This service runs independently from `moe-sticker-bot` and publishes no host
ports. Bots opt in by joining `telegram_bot_api_net`, setting
`BOT_API_URL=http://telegram-bot-api:8081`, and mounting
`telegram-bot-api-data` read-only at `/var/lib/telegram-bot-api`.

Create the shared resources once:

```bash
docker network create telegram_bot_api_net
docker volume create telegram-bot-api-data
```

Copy `.env.example` to `.env`, add the Telegram application API ID/hash, then
start the service:

```bash
docker-compose -f deploy/telegram-bot-api/compose.yaml up -d
```

Before moving each bot from `https://api.telegram.org`, stop that bot and call
its `logOut` Bot API method once. Start it against the local endpoint only after
`logOut` succeeds. Do not run the same bot against cloud and local Bot API
servers simultaneously.

The API ID/hash and bot tokens are secrets and must not be committed. Other
bots can reuse this service, but each client library must support Local Bot API
absolute file paths or mount the shared data volume as described above.
