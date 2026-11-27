# Sono Bot

Account linking uses `/login` with no username input. Open the Sonosphere authorization
link in the private response, approve access, then click Confirm authorization.
`/connect` is an alias for the same flow. SONOSPHERE_SHARED_SECRET is required.
Older username-linked records are retained; this change disables new username linking.

A Go Discord bot using [Disgo](https://github.com/disgoorg/disgo) and [Sonosphere](https://sonosphere.fm), with persistent SQLite account links.

## Features

See [FEATURE.md](FEATURE.md) for the complete feature list.

## Setup

1. Install Go 1.24 or newer.
2. Create an application in the [Discord Developer Portal](https://discord.com/developers/applications), open **Bot**, and obtain its bot token.
3. Under **OAuth2 → URL Generator**, select the `bot` and `applications.commands` scopes. Give the bot **View Channels**, **Send Messages**, and **Embed Links** permissions, then open the generated URL to invite it to your server. For threads, also grant **Send Messages in Threads**.
4. In [Sonosphere](https://sonosphere.fm), open **Settings → Applications** and create API credentials. Account authorization requires the API key and shared secret.
5. Set the credentials and start the bot:

   ```sh
   export DISCORD_TOKEN='your-bot-token'
   export SONOSPHERE_API_KEY='your-sonosphere-api-key'
   export SONOSPHERE_SHARED_SECRET='your-sonosphere-shared-secret'
   go run ./cmd/sono-bot
   ```

The bot registers its slash commands globally on startup. Discord may take a little time to show newly registered commands. Stop the bot with Ctrl+C.

Startup logs identify database initialization, command registration and gateway connection.
Commands register together through Discord's bulk endpoint in one request.
After a successful registration, set `SKIP_COMMAND_REGISTRATION=true` to skip that step
on subsequent runs. Set it back to `false` after adding or changing command definitions.
History sync requests 1,000 listens per page and uses prepared batch inserts.
`SONOSPHERE_REQUEST_INTERVAL_MS` controls minimum API request spacing (default 20ms;
set to 0 for no fixed pacing). Server rate-limit responses still trigger cooldowns.
Servers that cap pages at 100 remain supported without truncating the history sync.

### FM options and settings

`/fm` has named layout, tracks, cover, buttons, footer and message fields.
Text example: `.fm embedmini tracks=2 buttons=profile,spotify footer=off -- good song`.
All layouts render embeds, including legacy text-layout aliases.
Use `/fmsettings setting:layout value:embedmini` to save a default; settings include
layout, tracks, message, footer, buttons and cover. `/settings scope:server` shows
server settings to managers. Service buttons open searches, not verified track links.

FM settings provide native dropdowns and a multi-select button picker. `/fmsettings`
has direct named choices; only custom messages/footer text require writing free text.
Recent, search and top-list slash commands expose page and period fields; album/track
statistics accept a separate artist to disambiguate same-title releases.

Countrychart supports dark/light/ocean/synthwave map themes. Judge requires
JUDGE_API_URL, JUDGE_API_KEY and JUDGE_MODEL for an OpenAI-compatible provider.
Discogs links are unverified public usernames, not OAuth. A personal token supplied
through the dedicated private slash option supports authorized private reads and
optional collection value display; the token is not stored.
Music scrobbling is opt-in: ENABLE_MUSIC_SCROBBLING=true, ENABLE_MESSAGE_CONTENT=true,
MUSIC_BOT_IDS plus the required portal intents/signing secret; producers must use the
trusted sono-music/v1 Now Playing protocol. This is not arbitrary music-bot support.

### Spotify remote

Enable with ENABLE_SPOTIFY_REMOTE=true and SPOTIFY_ENCRYPTION_KEY (standard padded
base64 encoding of 32 bytes; keep it stable). OAuth needs SPOTIFY_CLIENT_ID,
SPOTIFY_REDIRECT_URI and SPOTIFY_LISTEN_ADDRESS. The configured redirect must reach
the bot's HTTP callback listener and match the Spotify application configuration.
`/spotifyremote` is always private; choose connect/status/disconnect or playback
actions from its dropdown. Playback requires an active Spotify device and the
necessary Spotify account entitlement. Authorization has not been live-verified.

Autoposter exposes schedule/now/off plus frequency and kind choices. It reports the
previous complete UTC calendar week/month, rather than a rolling lookback window.

`/refreshmembers` refreshes the guild roster for server managers. Set
`ENABLE_GUILD_MEMBERS=true` and enable Server Members Intent in Discord's developer
portal to receive ongoing member/role/leave events. Roster refresh itself uses REST.
Two low-frequency destructive helpers, removeallfriends and killallcrowns, are now
mention/text-only to keep new settings/member commands within the 100-slash limit.
If `go run ./cmd/sono-bot` prints nothing at all, Go is still compiling before the program starts;
`go build -o sono-bot ./cmd/sono-bot` followed by `./sono-bot` separates compilation from startup.

The privileged **Message Content Intent** is not required: Discord provides message content when the bot is mentioned. Mention commands accept either mention format, extra whitespace, and case-insensitive command names.

The bot automatically loads `.env` from the current working directory on startup. Copy `.env.example` to `.env` and fill in your credentials, or export the variables in your shell. Existing environment variables take precedence over `.env` values. A missing `.env` is fine; a malformed file produces a startup error. Keep credentials private.

## Account storage and Sonosphere behavior

- SQLite stores account links, authorization sessions, preferences, cached and imported history, and feature state. The default file is `sono-bot.db` in the working directory; set `DATABASE_PATH` to change it. Its parent directory must already exist and be writable. Keep the database on persistent storage for deployments and protect it as credential-bearing data.
- `/login` and `/connect` authorize through Sonosphere and save the resulting session key. The bot never asks for a Sonosphere password.
- `/remove` deletes the requesting user's stored mapping. It does not delete Sonosphere data or existing Discord messages.
- `/fm` fetches fresh data from `https://sonosphere.fm/2.0/` using the Last.fm-compatible `user.getRecentTracks` method. Your player must already be scrobbling to Sonosphere for tracks to appear.
- Outbound Sonosphere API calls use configurable request pacing and a cooldown after rate limits. Rate-limited and unavailable services return a retry message.
- Slash commands are deferred before network calls so slow Sonosphere responses do not expire Discord's initial interaction deadline.

### Switching an existing installation

Replace `LASTFM_API_KEY` with `SONOSPHERE_API_KEY` from Sonosphere and configure `SONOSPHERE_SHARED_SECRET` for authorization. Existing database mappings are preserved; each user should run `/login` again and approve access on Sonosphere. Until relinked, the stored username is looked up on Sonosphere. The bot no longer contacts Last.fm.

## Build

The executable lives in `cmd/sono-bot/`. Packages and tests live in `internal/`,
with embedded map data in `internal/application/assets/`.
Run these commands from the project root, where `go.mod` and `.env` live.

```sh
go build -o sono-bot ./cmd/sono-bot
./sono-bot
```

Set `DISCORD_TOKEN`, `SONOSPHERE_API_KEY` and `SONOSPHERE_SHARED_SECRET` in the environment or `.env` before running the compiled binary too. SQLite uses a pure-Go driver; no C compiler or system SQLite installation is required.

## History and optional integrations

History commands use `/update` and a background resumable sync; their results are based on the cached history.
Use `/help` for the currently registered commands. Some management helpers are text-only
to remain within Discord's 100 top-level slash-command limit.

Lyrics use **[lrc.red](https://lrc.red)**. Set `LRC_RED_CONTACT_EMAIL` to your real operator
email so requests meet its identification requirements. Lyrics responses credit and link
back to lrc.red. `/lyrics` accepts `Artist | Track` or defaults to your latest track.

Set `SONOSPHERE_SHARED_SECRET` to enable private `/connect` authorization and signed
write commands. Session keys and webhook tokens are stored in SQLite; protect that file.
Enable `ENABLE_MESSAGE_CONTENT=true` and Discord's Message Content Intent for unmentioned
prefix commands and game guesses.

## Imported Sonosphere commands

Regular commands and imported variants share the Sonosphere request client,
including response caching, bounded concurrency and rate-limit backoff. Writes
are never cached. Album/track queries accept `Artist - Title`, `Artist — Title`
and `Artist | Title`; bare queries can use Sonosphere search when no unique
cached match exists. Ambiguous cached titles still require an artist.

Charts reuse bulk API artwork metadata without changing cached/import-aware
rankings, fall back to individual artwork lookups, and remove unused rows.
Text commands show typing while running. Enable `SONOSBOT_DEBUG=true` for
command-duration logging. Server-only slash commands advertise their contexts
and management permissions to Discord; existing runtime role checks still apply.

The `sonosbot` command framework, API client, chart renderer, index and responses
are integrated under `internal/`. Existing commands continue to use the full
cached history and import-aware statistics. Use `/live command:profile` or
`.live profile` for the imported API-backed response variants. `/live` responses
are private. Examples:

```text
.live help
.live profile sp:username
.live recap monthly
.live year last
.live similar björk
.live genre shoegaze
.live topgenres monthly
.live whoknowsgenre hyperpop
.live friends
```

`similar`, `whoknowsgenre`, `sonosphere` and `serversettings` also work directly
as text commands. Imported aliases are merged where they do not conflict with
existing names. `sp:username`, `sono:username` and `lfm:username` select listeners.
Account lifecycle, writes, games, crowns, server rankings and administration use
the existing handlers and permission checks. The imported profile includes a
ListenBrainz weekly graph; its year and recap variants use the compatible stats API.

The library index refreshes stale accounts every ten minutes, using a 48-hour
freshness threshold by default. It stores up to 5,000 artists and 3,000 albums and
tracks per account, separately from full listening history. Existing SQLite
tables are preserved; imported friends/crown tables use separate names.

| Variable | Purpose |
| --- | --- |
| `SONOSBOT_PREFIX` | Default text prefix; defaults to `.`. |
| `SONOSBOT_DB` | Database path fallback when `DATABASE_PATH` is unset. |
| `SONOSBOT_TEXT_COMMANDS` | Enable Message Content Intent; existing `ENABLE_MESSAGE_CONTENT` also works. |
| `SONOSBOT_MEMBERS_INTENT` | Enable member tracking; existing `ENABLE_GUILD_MEMBERS` also works. |
| `SONOSBOT_DEV_GUILD_ID` | Register slash commands to one development guild. |
| `SONOSBOT_OWNER_IDS` | Comma- or space-separated Discord IDs granted bot-management access. |
| `SONOSBOT_INDEX_MAX_AGE_HOURS` | Library-index freshness threshold; defaults to `48`. |
| `SONOSBOT_DEBUG` | Enable debug logging. |
| `SONOSPHERE_BASE_URL` | Sonosphere API root; defaults to `https://sonosphere.fm`. |

### Package layout

```text
cmd/sono-bot/          executable
internal/application/ existing history, imports, integrations and gateway wiring
internal/bot/         typed command framework, responses and pagination
internal/commands/    imported command handlers and response templates
internal/sonosphere/  compatible API clients and response types
internal/store/       imported library index and persistence
internal/chart/       imported chart and pixel-game rendering
```

## Docker

```sh
docker build -t sono-bot .
docker run -d --env-file .env -v sono-bot-data:/data sono-bot
# Or use the bundled Compose configuration:
docker compose up -d --build
```

The container runs as an unprivileged user and stores SQLite data under `/data`.
To reuse an existing installation, mount the directory containing `sono-bot.db`
at `/data`. The image includes CA certificates and timezone data. For Spotify
OAuth, publish the configured callback listener port separately.

## Verify

```sh
go test -race ./...
go vet ./...
```

Tests use a local mock Sonosphere server and temporary SQLite databases, with no Discord or Sonosphere credentials required.
