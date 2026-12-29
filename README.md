# feed-bot

A Telegram bot that watches sites and blogs and messages you when something new is posted.

## Commands

| Command | What it does |
| --- | --- |
| `/add <url>` or just a link | Follow a site |
| `/list` | Show followed sites and their errors |
| `/remove <id>` | Stop following a site |
| `/check` | Check all sites now |

When you add a site, the bot looks for its RSS or Atom feed. If there is none, it watches
the page for new links below the same path (for example `/news/...`). Posts that already
exist when you add a site are not sent.

If you add a site that is already followed, the bot warns you and adds nothing. This also
covers other addresses of the same site and feeds whose posts are all known already.

## Setup

1. Create a bot with [@BotFather](https://t.me/BotFather) and copy its token.
2. Create `.env`:

   ```
   TELEGRAM_BOT_TOKEN=...
   ```

3. Start the bot and send it any message. It replies with your chat ID.
4. Add `TELEGRAM_CHAT_ID=<id>` to `.env` and start the bot again. It ignores all other chats.

```sh
docker build -t feed-bot .
docker run -d --name feed-bot --restart unless-stopped \
  --env-file .env -v feed-bot-data:/data feed-bot
```

Run only one instance per bot token.

Every merge to `master` also publishes the image as `ghcr.io/gilgameshfreedom/feed-bot:latest`
and `:sha-<commit>`.

## Releases

Push a version tag from an up-to-date `master`:

```sh
git tag v1.0.0
git push origin v1.0.0
```

This publishes the image as `:1.0.0` and creates a GitHub release with notes generated from
the merged pull requests. `:latest` always follows `master`.

## Settings

| Variable | Default | |
| --- | --- | --- |
| `TELEGRAM_BOT_TOKEN` | | Required |
| `TELEGRAM_CHAT_ID` | | The only chat the bot obeys |
| `POLL_INTERVAL` | `15m` | At least `1m` |
| `DB_PATH` | `feed-bot.db` (`/data/feed-bot.db` in Docker) | SQLite file with sites and seen posts |
