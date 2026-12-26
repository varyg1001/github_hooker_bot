# github_hooker_bot

A self-hosted Telegram bot for tracking commits across public and private GitHub repositories. Run one Go binary or Docker container for your own Telegram account. It only needs outbound HTTPS.

Send `/watch varyg1001/nyaa-rss-to-tg` to follow the default branch. The bot confirms the current commit and sends a summary when the branch changes.

> **example/api** · `main`
>
> 2 new commits<br>
> `31d757c` Fix config reload — Alex<br>
> `481fa70` Update the Docker example — Sam

Each summary links to individual commits and has buttons for the repository and comparison. It shows the latest five subjects for larger batches.

## Quick start

Create a dedicated bot with [@BotFather](https://t.me/BotFather) using `/newbot`. In a fresh checkout, prepare the config and persistent database directory.

```sh
test -e .env || cp .env.example .env
chmod 600 .env
mkdir -p data
chmod 700 data
```

Set `TELEGRAM_BOT_TOKEN` in `.env`. Leave `TELEGRAM_CHAT_ID` blank for the first run. Choose one way to start the bot.

### Docker Compose

```sh
docker compose up -d --build
docker compose logs -f
```

The container defaults to UID and GID 1000. If your Linux IDs differ, set `BOT_UID` and `BOT_GID` in `.env` to the values of `id -u` and `id -g` so it can write to `data/`. After editing `.env`, run `docker compose up -d --force-recreate`.

### Local Go build

Use Go 1.24 or newer. The first run downloads the [pure Go SQLite driver](https://pkg.go.dev/modernc.org/sqlite) and its dependencies. The automated tests use temporary SQLite files and simulated HTTP responses. They require no tokens.

```sh
go mod tidy
go test -v ./...
go run .
```

Stop the process with Ctrl+C and run `go run .` again after editing `.env`. To produce a standalone binary, run `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" .`.

## Sign in with GitHub

Send `/start` privately to your bot. During setup it only returns the sender's numeric ID. Set `TELEGRAM_CHAT_ID` in `.env` to your own ID. No one can claim ownership through Telegram.

### One-time GitHub App setup

1. [Register a GitHub App](https://github.com/settings/apps/new?contents=read&webhook_active=false&public=false). Choose a unique name and a homepage URL, such as your GitHub profile. Enable **Device Flow**, leave the callback URL blank and disable **Webhook**. Keep expiring user tokens enabled.
2. Under **Repository permissions**, grant **Contents → Read-only**. Keep the installation restricted to your account for personal repositories.
3. Create the app, then open **Install App** in its settings and install it on the repositories to monitor. For an organization, the app must be available to and installed on that organization. Approval may be required.
4. Copy the **Client ID** from the app's General settings into `GITHUB_CLIENT_ID` in `.env`. Leave `GITHUB_TOKEN` empty. No client secret, private key or public callback server is needed. Restart the bot.

### Connect from Telegram

Send `/connect`, tap **Sign in on GitHub**, and enter the short code on [github.com/login/device](https://github.com/login/device). Check the app name before approving. The bot confirms the connection automatically. Send `/cancel` to stop waiting or `/connect` again if the code expires. Sign-in itself does not subscribe you to any repositories.

The bot uses [GitHub device flow](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app#using-the-device-flow-to-generate-a-user-access-token) and can access private repositories available to both your account and the app installation. It saves one encrypted session in SQLite, using the Telegram bot token to derive the key, and [refreshes it](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/refreshing-user-access-tokens) on demand. After changing the bot token or GitHub client ID, use `/connect` again.

Use `/disconnect` to forget the local session while keeping watches and manually configured tokens. To revoke the authorization on GitHub too, go to [Authorized GitHub Apps](https://github.com/settings/apps/authorizations).

### Optional manual tokens

You can skip the GitHub App and use a [fine-grained token](https://github.com/settings/personal-access-tokens/new) granting **Contents → Read-only** to selected repositories. Store it in `GITHUB_TOKEN` or the matching owner variable. See [GitHub's token guide](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens).

## Test a private repository

1. Choose a private repository with at least one commit. Confirm it is included in the app installation or token permissions.
2. For a short test, set `GITHUB_POLL_INTERVAL=30` and restart the bot.
3. Send `/latest owner/repo`, then `/watch owner/repo` with your actual repository name. Both should show the current commit. Check `/list` for one subscription.
4. Push a small change to the default branch. Expect one alert with a linked commit and comparison button after the next check. Restart the bot. The watch should remain in `/list` without replaying the alert.
5. Send `/unwatch owner/repo` to clean up. Set the interval back to 300 and restart for normal use.

For a separate test branch, create the branch first, then include its name in both commands, for example `/watch owner/repo bot-test` and `/unwatch owner/repo bot-test`.

## Configuration

The binary reads simple `KEY=value` lines from `.env`. Process environment variables take precedence. Keep comments on separate lines.

| Variable | Purpose |
| --- | --- |
| `TELEGRAM_BOT_TOKEN` | Required BotFather token |
| `TELEGRAM_CHAT_ID` | Owner's positive Telegram user ID. Leave blank for setup only |
| `GITHUB_CLIENT_ID` | GitHub App client ID for `/connect` |
| `GITHUB_TOKEN` | Optional fallback when there is no owner-specific token or connected account |
| `GITHUB_TOKEN_VARYG1001` | Example override for `varyg1001/*`. Replace hyphens with underscores, e.g. `GITHUB_TOKEN_MY_ORG` for `my-org` |
| `GITHUB_POLL_INTERVAL` | Seconds between checks, 15 to 86400, default 300 |
| `DATABASE_PATH` | SQLite file, default `data/github_hooker_bot.db`. Keep it under `data/` for Docker persistence |

The bot first checks for a matching owner token, then a connected GitHub session, then the fallback token. Without credentials it checks public repositories anonymously. Never paste tokens into Telegram. The bot sends commit subjects, author names, branch names and links to Telegram, including for private projects. Keep the environment file and data directory private.

### Upgrading from JSON

Copy the old `bot_token`, `chat_id` and `sleep` values into the corresponding environment variables. Move each `github_tokens` entry to its owner-specific variable. The first startup with a configured Telegram owner automatically imports a matching `cache.json` beside the new database. The old file remains unchanged. Each database belongs to one Telegram ID. To switch accounts, use a separate data directory without the old cache.

## Commands

| Command | What it does |
| --- | --- |
| `/connect` | Sign in with GitHub |
| `/cancel` | Stop a pending sign-in |
| `/disconnect` | Remove the local login |
| `/watch owner/repo [branch]` | Start following a branch from its current commit |
| `/latest owner/repo [branch]` | Preview the latest commit without subscribing |
| `/list` | Show subscriptions and access warnings |
| `/unwatch owner/repo [branch]` | Remove the matching subscription |
| `/settings` | Show the watch count and polling interval |
| `/help` | Show usage |

You can also paste a GitHub repository URL in place of `owner/repo`. Branch names are case-sensitive. Omit the branch to track the repository's default branch. Use the same form when removing a watch. The aliases `/newintegration`, `/listintegrations` and `/delintegration` work too.

## How delivery works

The bot uses [Telegram long polling](https://core.telegram.org/bots/api#getupdates) and the [GitHub commits API](https://docs.github.com/en/rest/commits/commits). Run a single instance per bot token with no Telegram webhook configured. No public endpoint or repository administrator access is required.

- Each watch checks its branch tip and compares changes since the last delivered commit. Multiple pushes between checks produce one summary. A push undone before the next check may be missed.
- Subscriptions and commit IDs persist in SQLite. A failed alert is retried on a later check. If Telegram accepts a send but the process stops before saving, a duplicate is possible.
- A missing branch or revoked token triggers one warning until access returns. For a renamed repository, remove the old watch and add the new name.
- Anonymous requests share a [60 requests per hour per IP budget](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api). At five-minute intervals, four watches use about 48 checks per hour, plus comparisons and commands. Increase `GITHUB_POLL_INTERVAL` or configure tokens for larger sets.

## Development

This project was developed with AI assistance. Tests use simulated GitHub and Telegram responses and need no credentials.

## License

[MIT](LICENSE)
