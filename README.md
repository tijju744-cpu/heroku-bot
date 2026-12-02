# Heroku Controller Bot (Go)

Control your Heroku apps from Telegram: login, app listing, restart, logs, dynos, scaling, config variables, and maintenance mode.
Uses only the Go standard library, with no external dependencies.

<p align="left">
  <a href="https://dashboard.heroku.com/new?template=https://github.com/tijju744-cpu/heroku-bot">
    <img src="https://www.herokucdn.com/deploy/button.svg" alt="Deploy to Heroku">
  </a>
</p>

Click **Deploy to Heroku**, enter your Telegram bot token and Telegram user ID, then deploy the app.
After deployment, scale the `worker` process to `1` if it is not started automatically.

## Repo tree

```
heroku-bot/
├── cmd/
│   └── bot/
│       └── main.go            # entry point
├── internal/
│   ├── bot/
│   │   └── bot.go             # commands, buttons, session handling
│   ├── config/
│   │   └── config.go          # env / .env loader
│   ├── heroku/
│   │   └── heroku.go          # Heroku Platform API client
│   └── telegram/
│       └── telegram.go        # Telegram Bot API client
├── .env.example
├── .gitignore
├── Procfile
├── go.mod
└── README.md
```

## Setup

1. Create a bot with @BotFather and obtain its token.
2. Obtain your Telegram user ID from @userinfobot.
3. Copy `.env.example` to `.env` and fill in the values.
4. Obtain a Heroku API key from Heroku Dashboard → Account settings → API Key,
   or run `heroku authorizations:create` in the terminal (this creates a separate, revocable token).

```bash
cp .env.example .env
go run ./cmd/bot
```

In Telegram, send `/login <HEROKU_API_KEY>` to the bot. It deletes your message and stores the key encrypted in
`.heroku-bot-key-store`. The key store is ignored by Git and should not be committed. For durable login storage on
Heroku, set `BOT_APP_NAME` to the app running this bot. The encrypted key store will then also be saved as the
`BOT_ENCRYPTED_KEYS` config var; saved GitHub source URLs, read-only GitHub tokens, and deployed commit IDs use
`BOT_GITHUB_REPOS`, `BOT_ENCRYPTED_GITHUB_TOKENS`, and `BOT_GITHUB_REVISIONS`. Updating a config var restarts the Heroku dyno. Without `BOT_APP_NAME`, Heroku's
ephemeral filesystem means you may need to log in again after a dyno replacement or restart.

To connect GitHub, create a **fine-grained personal access token** limited to the required repositories with
**Contents: Read-only** (Metadata is read-only by default). Then, in a private Telegram chat with the bot, send
`/githublogin <TOKEN>`. The bot verifies the token and deletes the command message. Use `/githublogout` to remove it.
Never grant write permissions; Telegram chats are not end-to-end encrypted. Private repository archives are fetched
through GitHub's API, and the token is only sent to `api.github.com`.

To deploy source:

1. Send `/deploy <app-name>`, then upload a `.zip`, `.tar.gz`, or `.tgz` archive; or
2. Send `/deploy <app-name> <GitHub-URL>` (public or private if connected with `/githublogin`).

You can also send a GitHub repository, branch, or archive URL after `/deploy <app-name>`.
ZIP/GitHub archives are converted to the gzip-compressed tar format required by Heroku. The bot shows build output
and status updates in a live, terminal-style Telegram message. Branch/repository links are pinned to the exact commit
that is deployed.
When a GitHub URL is used, the bot remembers it for that app; use `/checkupdates <app-name>` to compare the
deployed commit with GitHub, and `/redeploy <app-name>` to fetch and deploy the latest commit.
ZIP deployments have no repository link to remember, so upload a new archive for each update.

To create a new Heroku app and deploy to it, send `/newapp <app-name> <public-GitHub-URL>`.
To let Heroku generate an app name, send `/newapp`, then upload an archive or send the GitHub URL after the app is created.

## Commands

Send `/start` in Telegram to open the button-based main menu. Choose an app to access its deployment, logs,
configuration, dyno, maintenance, and delete actions without typing the app name into every command.

| Command | Description |
|---|---|
| `/login <API_KEY>` | Log in to Heroku |
| `/logout` | Logout |
| `/githublogin <TOKEN>` | Connect a read-only GitHub token (delete message; use a private chat) |
| `/githublogout` | Disconnect GitHub |
| `/me` | Account info |
| `/apps` | List apps with restart/logs/dynos/maintenance buttons |
| `/newapp [name] [GitHub URL]` | Create a Heroku app and optionally deploy a GitHub source |
| `/createapp [name] [GitHub URL]` | Alias for `/newapp` |
| `/deleteapp <app>` | Permanently delete an app after inline confirmation |
| `/restart <app>` | Restart all dynos |
| `/logs <app>` | Send the last 100 log lines as a `.log` file |
| `/deploy <app> [GitHub URL]` | Deploy a GitHub source link or uploaded archive and show build progress |
| `/redeploy <app>` | Fetch and deploy the latest version from the app's saved GitHub URL |
| `/checkupdates <app>` | Compare the deployed GitHub commit with the latest commit |
| `/dynos <app>` | List dynos |
| `/scale <app> <type> <qty>` | Dyno scale, e.g. `/scale myapp worker 1` |
| `/config <app>` | Config vars (values masked) |
| `/setconfig <app> <KEY> <VALUE>` | Config var set |
| `/delconfig <app> <KEY>` | Config var delete |
| `/maintenance <app> <on\|off>` | Maintenance mode |

## Deploy the bot to Heroku

```bash
heroku create my-controller-bot
heroku config:set BOT_TOKEN=xxxx ALLOWED_USER_IDS=123456789 BOT_APP_NAME=my-controller-bot --app my-controller-bot
git push heroku main
heroku ps:scale worker=1
heroku logs --tail --dyno worker --app my-controller-bot
```

This is a Telegram long-polling bot, so it runs as one `worker` dyno and does not need a web process or `$PORT`.
The Heroku Go build directives in `go.mod` build `./cmd/bot` into `bin/bot`, which is started by the `Procfile`.

## Run on a Linux VPS

Install Go 1.26 or newer and GNU Make, then configure the environment:

```bash
cp .env.example .env
# Edit .env and set BOT_TOKEN and ALLOWED_USER_IDS.
make build
make start
```

`make start` builds and runs the bot in the foreground. For a persistent service that starts on boot, use systemd:

1. Put the project at `/opt/heroku-bot`, create a `heroku-bot` system user, and make that user the owner of the project directory.
2. Create `/etc/heroku-bot.env` with `BOT_TOKEN` and `ALLOWED_USER_IDS` (and optionally `BOT_APP_NAME`); restrict access to this file.
3. Copy `deploy/heroku-bot.service.example` to `/etc/systemd/system/heroku-bot.service`.
4. Run:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now heroku-bot
sudo journalctl -u heroku-bot -f
```

## Security notes

- `ALLOWED_USER_IDS` is required; otherwise the bot will not start, and only listed users can use it.
- The Heroku API key is encrypted in the local key store; do not commit that file. Heroku dyno filesystems are ephemeral.
- GitHub tokens are encrypted in storage, but Telegram bot chats are not end-to-end encrypted. Use a fine-grained,
  repo-scoped, read-only token and send it only in a private chat.
