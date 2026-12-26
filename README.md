# github_hooker_bot

A self-hosted Telegram bot for tracking commits across public and private GitHub repositories. Run one Go binary or Docker container for your own Telegram account. It only needs outbound HTTPS.

Send `/watch varyg1001/nyaa-rss-to-tg` to follow the default branch. The bot confirms the current commit and sends a summary when the branch changes.

> **example/api** · `main`
>
> 2 new commits<br>
> `31d757c` Fix config reload — Alex<br>
> `481fa70` Update the Docker example — Sam

Each summary links to individual commits and has buttons for the repository and comparison. It shows the latest five subjects for larger batches.

## Docker Compose

1. Create a dedicated bot with [@BotFather](https://t.me/BotFather) using `/newbot`. Keep the token private.
2. In the project directory, prepare the config and persistent cache directory.

   ```sh
   cp config.json.example config.json
   chmod 600 config.json
   mkdir -p data
   chmod 700 data
   ```

3. Put your Telegram token in `bot_token`. Leave `chat_id` empty on the first run. If your Linux user or group ID differs from 1000, run `printf 'BOT_UID=%s\nBOT_GID=%s\n' "$(id -u)" "$(id -g)" > .env` in a fresh checkout so the container can read the config and write its cache.
4. Start the bot.

   ```sh
   docker compose up -d --build
   docker compose logs -f
   ```

5. Send `/start` privately to your bot. During setup it only returns the sender's numeric ID. No one can claim ownership through Telegram. Copy your own ID into `chat_id` as a string, add any GitHub tokens, then run `docker compose up -d --force-recreate`.
6. Send `/latest varyg1001/nyaa-rss-to-tg` as a quick check, then use `/watch` for each repository.

## Configuration

Example `config.json` with two GitHub owners. Replace the sample values locally.

```json
{
  "bot_token": "123456789:replace_me",
  "chat_id": "123456789",
  "sleep": 300,
  "github_tokens": {
    "your-username": "replace_with_personal_token",
    "your-organization": "replace_with_org_token"
  }
}
```

- `chat_id` is the owner's private Telegram user ID. Commands from other accounts, groups and forwarded messages are ignored after setup.
- `sleep` is the delay in seconds between checks. The default is 300. Valid values range from 15 to 86400.
- `github_tokens` maps each GitHub user or organization to a token. Keys match the first part of `owner/repo`, ignoring case. Owners without an entry are checked anonymously. Use `{}` to follow public projects anonymously.

For private projects, create a [fine-grained personal access token](https://github.com/settings/personal-access-tokens/new) for the corresponding resource owner. Select the repositories you want to monitor and grant **Contents → Read-only**. Organizations may require approval. See [GitHub's token guide](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) and [commit permissions](https://docs.github.com/en/rest/commits/commits).

Never paste tokens into Telegram. The bot sends commit subjects, author names, branch names and links to Telegram, including for private projects. Keep the config and data directory private. Each cache belongs to one Telegram ID. Use a fresh data directory if you change owners.

## Commands

| Command | What it does |
| --- | --- |
| `/watch owner/repo [branch]` | Start following a branch from its current commit |
| `/latest owner/repo [branch]` | Preview the latest commit without subscribing |
| `/list` | Show subscriptions and access warnings |
| `/unwatch owner/repo [branch]` | Remove the matching subscription |
| `/settings` | Show the watch count and polling interval |
| `/help` | Show usage |

You can also paste a GitHub repository URL in place of `owner/repo`. Branch names are case-sensitive. Omit the branch to track the repository's default branch. Use the same form when removing a watch. The aliases `/newintegration`, `/listintegrations` and `/delintegration` work too.

## Building from source

Go 1.24 or newer is required. There are no external Go dependencies. Follow the same configuration steps as above and restart the binary after changing the config.

```sh
go test ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" .
./github_hooker_bot
```

## How delivery works

The bot uses [Telegram long polling](https://core.telegram.org/bots/api#getupdates) and the [GitHub commits API](https://docs.github.com/en/rest/commits/commits). Run a single instance per bot token with no Telegram webhook configured. No public endpoint or repository administrator access is required.

- Each watch checks its branch tip and compares changes since the last delivered commit. Multiple pushes between checks produce one summary. A push undone before the next check may be missed.
- Subscriptions and commit IDs persist in `data/cache.json`. A failed alert is retried on a later check. If Telegram accepts a send but the process stops before saving, a duplicate is possible.
- A missing branch or revoked token triggers one warning until access returns. For a renamed repository, remove the old watch and add the new name.
- Anonymous requests share a [60 requests per hour per IP budget](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api). At five-minute intervals, four watches use about 48 checks per hour, plus comparisons and commands. Increase `sleep` or configure tokens for larger sets.

## Development

This project was developed with AI assistance. Tests use simulated GitHub and Telegram responses and need no credentials.

## License

[MIT](LICENSE)
