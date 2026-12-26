# github_hooker_bot

A self-hosted Telegram bot for tracking commits across public and private GitHub repositories. Run one Go binary or Docker container for your Telegram account, groups and forum topics. It only needs outbound HTTPS.

Send `/list` in the chat or topic where you want alerts. Choose **+ Add repository**, select a repository and pick a branch. You can also use `/watch varyg1001/nyaa-rss-to-tg` to follow the default branch directly.

> **example/api** · `main`
>
> 2 new commits<br>
> `31d757c` Fix config reload — Alex<br>
> `481fa70` Update the Docker example — Sam

Each summary links to individual commits and has buttons for the repository and either a single commit or a comparison. It shows the latest five subjects for larger batches.

## Quick start

Create a dedicated bot with [@BotFather](https://t.me/BotFather) using `/newbot`. In a fresh checkout, prepare the config and persistent database directory.

```sh
test -e .env || cp .env.example .env
chmod 600 .env
mkdir -p data
chmod 700 data
```

Set `TELEGRAM_BOT_TOKEN` in `.env`. Set `TELEGRAM_OWNER_ID` to your positive Telegram user ID. To discover it, leave all IDs blank, start the bot and send `/start` privately. Save your ID and restart. Choose one way to start the bot.

### Docker Compose

The included [`docker-compose.yml`](docker-compose.yml) runs the container read-only, without Linux capabilities, as an unprivileged user.

```sh
docker compose up -d --build
docker compose logs -f
```

The `:Z` volume flag relabels `./data` for SELinux hosts (Fedora, RHEL, Podman); omit it on non-SELinux systems (Debian, Ubuntu, macOS, Windows). The container defaults to UID and GID 1000. If your Linux IDs differ, set `BOT_UID` and `BOT_GID` in `.env` to the values of `id -u` and `id -g` so it can write to `data/`. After editing `.env`, run `docker compose up -d --force-recreate`. Stop with `docker compose down`.

### Docker CLI (`docker run`)

```sh
docker build -t github_hooker_bot:latest .
docker run -d \
  --name github_hooker_bot \
  --env-file .env \
  -v "$PWD/data:/app/data" \
  --user "$(id -u):$(id -g)" \
  --read-only \
  --cap-drop=ALL \
  --security-opt=no-new-privileges:true \
  --restart unless-stopped \
  github_hooker_bot:latest
```

On SELinux hosts or with Podman, replace `docker` with `podman` and mount `-v "$PWD/data:/app/data:Z"`.

### Local Go build

Use Go 1.27 or newer. The first run downloads the [pure Go SQLite driver](https://pkg.go.dev/modernc.org/sqlite) and its dependencies. The automated tests use temporary SQLite files and simulated HTTP responses. They require no tokens.

```sh
go test -v ./...
go run ./cmd/github_hooker_bot
```

Stop the process with Ctrl+C and run `go run ./cmd/github_hooker_bot` again after editing `.env`. To produce a standalone binary, run `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o github_hooker_bot ./cmd/github_hooker_bot`.

### Linux `systemd` service

After building the standalone binary into `/opt/github_hooker_bot` with `.env` (`0600`) and `data/` (`0700`) owned by the service user, create `/etc/systemd/system/github-hooker-bot.service`:

```ini
[Unit]
Description=GitHub commit alerts for Telegram
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=github-hooker
Group=github-hooker
WorkingDirectory=/opt/github_hooker_bot
EnvironmentFile=/opt/github_hooker_bot/.env
ExecStart=/opt/github_hooker_bot/github_hooker_bot
Restart=on-failure
RestartSec=10
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/opt/github_hooker_bot/data

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now github-hooker-bot
sudo journalctl -u github-hooker-bot -f
```

## Repository menu

Send `/list` to see subscriptions for the current destination. The buttons expire after five minutes of inactivity or a restart. Send `/list` again to get a fresh menu.

- **+ Add repository** combines the [repositories GitHub lists](https://docs.github.com/en/rest/repos/repos#list-repositories-for-the-authenticated-user) for all configured tokens, eight per page (capped at 2,000 repositories per token). A check mark means that at least one branch is already watched here. Use `/list keyword` to filter by owner or repository name; tapping **Back** from branch selection keeps your current page and search filter without refetching. Search terms you type in a group are visible to its members.
- **Follow default** tracks the repository's default branch even if it changes. Picking a branch by name pins the watch to that branch. Select a watched repository in the picker to add another branch.
- **Select an existing watch** on the first screen to change branch, pause, resume or unwatch. Changing branches starts from the new branch's current commit. Paused watches skip polling. Resuming skips commits made during the pause.
- **Settings** controls menu visibility for the whole group. Private is the default. Group mode requires confirmation because members can see the names of private repositories in the picker. Only the owner can operate the buttons. Switching back to Private invalidates open menus but cannot recall names already shown.

In private mode, only current subscriptions appear on the group's list. Tap a button and press **Start** in your DM if Telegram prompts you. The bot remembers the original group and topic, even when your configured default is different. Once you select a branch, the bot confirms it in the target chat. The group setting persists in SQLite and needs no environment variable.

## Groups and topics

Only the configured owner can run commands. Add the bot to a group where it can send messages. Send commands from your personal account, with anonymous admin mode off. In a group, address the bot explicitly, replacing `YourBot` with its actual username.

```text
/id@YourBot
/watch@YourBot owner/repo main
/list@YourBot
/unwatch@YourBot owner/repo main
```

- **Group or forum topic** — run `/watch` in the exact destination. Repeat in another chat or topic to receive separate notifications there. Each destination has its own subscriptions and delivery history.
- **Private chat** — by default, watches stay private. To manage one group from your DM, set `TELEGRAM_CHAT_ID` to its negative ID and optionally set `TELEGRAM_TOPIC_ID` to the topic number. Leave the topic blank for a regular group or the general chat. Restart after editing the config.
- **Private override** — when a default group is configured, use `/watch owner/repo --here`, `/list --here` and `/unwatch owner/repo --here` in your DM for private subscriptions. Existing private watches remain private after upgrading. Changing the default never moves a saved subscription.

Command replies, including `/latest`, go back to the chat or topic where you sent them. Menus opened privately for a group show the group name or “Default group” and the topic number where applicable. Group members can see commit details even if they cannot open the repository on GitHub. Check the audience before watching a private repository.

## Test a private repository

Each self-hosted instance reads its own tokens from the environment. A single fine-grained token can cover several repositories under the same owner. For a different owner, create another token. You can also use separate tokens for different repositories in the same organization.

1. Send `/start` privately to your bot. During setup it only returns the sender's numeric ID. No one can claim ownership through Telegram. Save your own ID as `TELEGRAM_OWNER_ID`.
2. Create a [fine-grained GitHub token](https://github.com/settings/personal-access-tokens/new?name=github_hooker_bot&contents=read) for the repository owner. Choose **Only select repositories** and include a private test repository that has at least one commit. Grant **Contents → Read-only**. Organizations may require approval. See [GitHub's token guide](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) and [commit permissions](https://docs.github.com/en/rest/commits/commits).
3. Put the token in `GITHUB_TOKEN` or a numbered variable such as `GITHUB_TOKEN_1`. Set `GITHUB_POLL_INTERVAL=30` for a short test and restart the bot.
4. Send `/latest owner/repo`, then `/watch owner/repo` with your actual repository name. Both should show the current commit. Check `/list` for one subscription.
5. Push a small change to the default branch. Expect one alert with a linked commit and comparison button after the next check. Restart the bot. The watch should remain in `/list` without replaying the alert.
6. Send `/unwatch owner/repo` to clean up. Set the interval back to 300 and restart for normal use.

For a separate test branch, create the branch first, then include its name in both commands, for example `/watch owner/repo bot-test` and `/unwatch owner/repo bot-test`.

## Configuration

The binary reads simple `KEY=value` lines from `.env`. Process environment variables take precedence. Keep comments on separate lines.

| Variable | Purpose |
| --- | --- |
| `TELEGRAM_BOT_TOKEN` | Required BotFather token |
| `TELEGRAM_OWNER_ID` | Positive Telegram user ID authorized to manage subscriptions |
| `TELEGRAM_CHAT_ID` | Optional default group for commands sent in a DM. A legacy positive ID alone still sets the private owner |
| `TELEGRAM_TOPIC_ID` | Optional positive topic number in the default group |
| `GITHUB_TOKEN` | Optional default token |
| `GITHUB_TOKEN_1`, `GITHUB_TOKEN_2`, `GITHUB_TOKEN_MY_ORG` | Optional extra tokens. Use numbers or descriptive labels. Existing owner-specific names still work. |
| `GITHUB_POLL_INTERVAL` | Seconds between checks, 15 to 86400, default 300 |
| `DATABASE_PATH` | SQLite file, default `data/github_hooker_bot.db`. Keep it under `data/` for Docker persistence |
| `BOT_UID`, `BOT_GID` | Optional, Docker Compose only. Host UID and GID used to run the container (default `1000`) |

### Example `.env` configurations

Minimal private DM setup:

```ini
TELEGRAM_BOT_TOKEN=123456789:replace-with-botfather-token
TELEGRAM_OWNER_ID=123456789
GITHUB_TOKEN=github_pat_replace_me
```

Group or forum topic default with multiple GitHub tokens:

```ini
TELEGRAM_BOT_TOKEN=123456789:replace-with-botfather-token
TELEGRAM_OWNER_ID=123456789
TELEGRAM_CHAT_ID=-1001234567890
TELEGRAM_TOPIC_ID=42
GITHUB_TOKEN=github_pat_default
GITHUB_TOKEN_1=github_pat_extra
GITHUB_TOKEN_MY_ORG=github_pat_org
```

Unset variables use the defaults in the table above.

### Automatic GitHub token selection

Keep your existing variable names. To add another token, use an unused `GITHUB_TOKEN_*` variable and restart the bot. Open a fresh `/list` menu after restarting.

The picker remembers which tokens listed each repository. After a successful branch or commit read, SQLite stores the variable name for that repository. Token values stay out of SQLite. The bot uses the saved preference across restarts, including for branch selection, commit checks and comparisons.

If there is no saved preference, the bot tries credentials that listed the repository first. An owner name such as `GITHUB_TOKEN_MY_ORG` gives a preference for `my-org` but does not restrict that token to a particular owner. Direct commands also work without opening the picker. Public repositories can still be checked anonymously.

On access errors, the bot tries other configured tokens once each. If an anonymous read hits GitHub's IP rate limit, the bot falls back to configured `GITHUB_TOKEN_*` credentials. Rate limits on an authenticated token and network errors do not trigger credential switching. If a repository appears in the menu but still returns 404, verify that a token covers that repository, has **Contents → Read-only**, and has any required organization approval.

Never paste tokens into Telegram. The bot sends commit subjects, author names, branch names and links to Telegram, including for private projects. It never sends commit author emails. The bot creates its database files readable only by its own user. Keep the environment file and data directory private.

## Commands

| Command | What it does |
| --- | --- |
| `/watch owner/repo [branch]` | Start following a branch from its current commit |
| `/latest owner/repo [branch]` | Preview the latest commit without subscribing |
| `/list [keyword]` | Manage subscriptions or search available repositories |
| `/unwatch owner/repo [branch]` | Remove the matching subscription |
| `/status` | Show watch counts, last poll time, and (in DM) rate-limit cooldowns |
| `/id` | Show the current chat ID and topic number (0 for no topic) |
| `/settings` | Show the polling interval and menu visibility |
| `/help` | Show usage |

You can also paste a GitHub repository URL (`http(s)://`, `www.github.com/`, trailing `/`, and `.git` suffixes are accepted) in place of `owner/repo`. GitHub Enterprise Managed User (EMU) owner names with underscores are supported. Branch names are case-sensitive. Omit the branch to track the repository's default branch. Use the same form when removing a watch. The aliases `/newintegration`, `/listintegrations` and `/delintegration` work too.

Example `/status` reply in a private DM:

> **Status**
>
> Watches · 4 active, 1 paused, 0 access errors<br>
> Destinations · 3<br>
> Poll interval · 300 seconds<br>
> Last poll · 2026-12-27 00:05:12 UTC (48s ago)<br>
> GitHub tokens · 2 configured

In a group chat, `/status` shows only the watch counts for that chat or topic along with the poll interval and last poll time.

## How delivery works

The bot uses [Telegram long polling](https://core.telegram.org/bots/api#getupdates) and the [GitHub commits API](https://docs.github.com/en/rest/commits/commits). Run a single instance per bot token with no Telegram webhook configured. No public endpoint or repository administrator access is required.

- Each watch checks its branch tip and compares changes since the last delivered commit. Multiple pushes between checks produce one summary. A push undone before the next check may be missed.
- On startup, the bot retries transient Telegram errors on `getMe` and registers its slash commands automatically with `setMyCommands`. It handles `SIGINT`/`SIGTERM` for graceful shutdown.
- Subscriptions and commit IDs persist in SQLite. A failed alert is retried on a later check. If Telegram accepts a send but the process stops before saving, a duplicate is possible.
- A missing branch, revoked token, or moved/renamed repository (HTTP 301/308) triggers one warning until access returns. For a renamed repository, remove the old watch and add the new name.
- Permanent Telegram delivery failures (such as the bot being kicked or a topic being deleted) automatically pause that watch and alert your private DM. When a regular group upgrades to a supergroup (`migrate_to_chat_id`), saved watches and menu settings migrate automatically.
- Watches of the same branch in several chats share one GitHub request per check. Default branch names are cached for ten minutes. Anonymous requests share a [60 requests per hour per IP budget](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api). At five-minute intervals, four watches use about 48 checks per hour, plus comparisons and commands. Increase `GITHUB_POLL_INTERVAL` or configure tokens for larger sets.

## Development

```text
cmd/github_hooker_bot/   entrypoint: loads the config and stops cleanly on SIGINT/SIGTERM
internal/config/         reads .env and the environment
internal/telegram/       Bot API client and message types
internal/github/         REST client, per-repository token choice and repository discovery
internal/store/          SQLite schema, upgrades and queries for watches and settings
internal/bot/            commands, menus and the polling loop that sends alerts
```

`bot` depends on the other four packages. `store` uses `github` for input validation and `telegram` for chat destinations. `github` and `telegram` know nothing about the rest, so each package can be tested on its own.

```sh
go vet ./...
go test -race ./...
```

CI runs the same checks plus `govulncheck` and a Docker build. Tests use simulated GitHub and Telegram responses and temporary SQLite files, so they need no credentials. This project was developed with AI assistance.

## License

[MIT](LICENSE)
