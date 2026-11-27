# Sono Bot Features

## Imported Sonosphere features

- API-backed variants of the imported command set through `live COMMAND`, available in text and private slash responses.
- Typed free-form argument parsing for imported commands, with command-specific help.
- Imported command aliases where they do not conflict with existing commands.
- Similar-artist discovery with indicators for artists already in the indexed library (`similar`).
- Genre information, wiki summaries, personal top artists and Sonosphere genre artists (`live genre`).
- Server genre-listening rankings (`whoknowsgenre`).
- API-backed top genres weighted using the top three genre tags of the top 60 artists (`live topgenres`).
- Live friends' now-playing tracks, ordered ahead of recent scrobbles (`live friends`).
- Adding or removing multiple friends in one command.
- ListenBrainz-compatible calendar-year summaries (`live year`).
- ListenBrainz weekly listening graphs on API-backed profiles (`live profile`).
- Multi-page API-backed listening recaps with an activity page (`live recap`).
- Imported embed response templates, formatting helpers and requester-owned first/previous/next/last pagination.
- A separate persistent top-library index containing up to 5,000 artists and 3,000 albums and tracks per account.
- Configurable background refresh of stale top-library indexes.
- `sp:username` user selectors alongside existing `sono:` and `lfm:` forms.
- Development-guild slash-command registration.
- Configurable default text prefix.
- Configurable bot-owner management IDs.
- Configurable Sonosphere API base URL.
- Optional debug logging.
- Multi-stage Docker builds with a non-root runtime, CA certificates and timezone data.
- Docker Compose deployment with persistent SQLite storage.

## Existing features

Each bullet describes one feature. Command names are shown without a prefix because
some helpers are text-only. Use `/help` for command usage; most commands support
slash input and `@Sono Bot command`, while unmentioned prefix commands require
Message Content Intent. Mention the actual bot instead of typing its display name.
History-based results depend on the cached history populated by `update`.

### Accounts and authorization

- Sonosphere account linking through a private authorization link and confirmation button (`login`, with `connect` as an alias).
- Linked Sonosphere profile display (`lastfm`, a compatibility name).
- Account logout that clears the link and authorization while preserving settings and cached history (`logout`).
- Account removal from the bot (`remove`).
- Saved Sonosphere authorization removal (`disconnect`).
- Loving tracks on Sonosphere (`love`).
- Removing loved-track status on Sonosphere (`unlove`).
- Manually submitting a scrobble to Sonosphere (`scrobble`).
- Paginated browsing of Sonosphere loved tracks (`loved`).

### Now playing and personal presentation

- Current-track display with a latest-scrobble fallback, artist, album, cover art and profile link (`fm`).
- Viewing another listener through supported commands using a Discord mention/ID or `sono:username`.
- Full, mini, tiny and compact FM embed layouts, including legacy text-layout aliases (`mode`, `fmsettings`).
- One-track or two-track FM displays.
- Custom FM messages.
- Default, hidden or custom FM footers.
- Configurable FM profile and service-search buttons for Spotify, Apple Music, YouTube and Genius.
- Still or animated FM cover selection.
- Per-invocation FM options that override saved defaults.
- Persistent FM preferences with native dropdowns and a multi-select button picker (`fmsettings`).
- Automatic artwork-derived or custom hexadecimal FM accent colors (`accent`).
- Up to five personal automatic FM emoji reactions (`userreactions`).
- Up to three server automatic FM emoji reactions (`serverreactions`).
- Personal and manager-only server settings overviews (`settings`).
- IANA timezone preferences (`localization`).
- Global WhoKnows visibility controls (`privacy`).
- Personal text-command shortcuts with list, set and removal actions (`shortcuts`).
- Server text-command shortcuts with list, set and removal actions (`servershortcuts`).
- Private responses for supported slash commands through the `private` option.

### Listening history and statistics

- Background, resumable Sonosphere history synchronization with progress reporting (`update`).
- Automatic retries for failed queued history-sync attempts.
- Periodic background history refreshes.
- Paginated recent listening history with an optional artist filter (`recent`).
- Paginated search across cached artists, albums and tracks (`search`).
- Scrobble counts for a selected period (`plays`).
- Paginated top artists for a selected period (`topartists`).
- Paginated top albums for a selected period (`topalbums`).
- Paginated top tracks for a selected period (`toptracks`).
- Cached listening profile statistics (`profile`).
- Artist statistics, defaulting to the latest artist (`artist`).
- Album statistics, defaulting to the latest album (`album`).
- Track statistics, defaulting to the latest track (`track`).
- Artist overview with discovery date (`artistoverview`).
- Artist-specific play counts (`artistplays`).
- Album-specific play counts with artist disambiguation (`albumplays`).
- Track-specific play counts with artist disambiguation (`trackplays`).
- Top tracks by an artist (`artisttracks`).
- Top albums by an artist (`artistalbums`).
- Top tracks on an album (`albumtracks`).
- Track metadata and known listening duration (`trackdetails`).
- Current artist, album and track listening streaks (`streak`).
- Historical consecutive artist listening streaks (`streakhistory`).
- First cached listen for an artist, album or track (`discoverydate`).
- Most recent cached listen for an artist, album or track (`lastlistened`).
- Artists first discovered during a selected period (`discoveries`).
- Largest listening gaps for artists (`gaps`).
- Largest listening gaps for albums (`albumgaps`).
- Largest listening gaps for tracks (`trackgaps`).
- Four-day top artist, album and track overview (`overview`).
- Monthly listening summaries for a calendar year (`year`).
- Period recaps covering artists, albums, tracks and listening time (`recap`).
- Estimated date for reaching a total scrobble target (`pace`).
- Estimated date for reaching an artist play target (`artistpace`).
- Track lookup at a numbered scrobble milestone (`milestone`).
- Numbered artist-play milestone lookup (`artistmilestone`).

### History imports

- Local Spotify history imports from basic or extended streaming-history JSON (`import`).
- Local Apple Music history imports from supported CSV exports (`import`).
- ZIP archive imports containing supported history files.
- Metadata matching for supported Apple Music exports missing artist names.
- Stored-import management and deletion (`import`).
- Imported artist, album and track metadata renaming (`importmodify`).
- Imported-history deletion by artist, album or track (`importmodify`).
- Import-edit previews before applying changes (`importmodify`).
- Sonosphere-only statistics that exclude stored imports (`importmode sonosphere-only`).
- Full merging of imported and Sonosphere history (`importmode full`).
- Import merging limited to history before the earliest cached Sonosphere scrobble (`importmode until-scrobbling`).
- Smart merging that prefers matching Sonosphere artist/track plays within 30 seconds (`importmode smart`).
- Suppression of private imports when a Sonosphere username is linked by multiple owners.
- Owner-scoped import counts, track inspection and merge diagnostics (`importdebug`; currently marked text-only but requires private context).

### Friends and listener comparisons

- Adding Sonosphere usernames as friends (`addfriend`).
- Removing individual friends (`removefriend`).
- Clearing the entire friends list (`removeallfriends`).
- Friends' latest cached tracks (`friends`).
- Cached artist-taste comparison with another Sonosphere listener (`taste`).
- Server-member similarity rankings using recent or all-time artist listening (`affinity`).
- Global registered-listener artist rankings (`globalwhoknows`).
- Global registered-listener album rankings (`globalwhoknowsalbum`).
- Global registered-listener track rankings (`globalwhoknowstrack`).
- Friend artist-listening rankings (`friendwhoknows`).
- Friend album-listening rankings (`friendwhoknowsalbum`).
- Friend track-listening rankings (`friendwhoknowstrack`).

### Server statistics and administration

- Server artist-listening rankings (`whoknows`).
- Server album-listening rankings (`whoknowsalbum`).
- Server track-listening rankings (`whoknowstrack`).
- Linked server-member listings (`members`).
- Server-wide top artists (`serverartists`).
- Server-wide top albums (`serveralbums`).
- Server-wide top tracks (`servertracks`).
- Server scrobble-count leaderboards (`scrobbleleaderboard`).
- Server known-listening-duration leaderboards (`timeleaderboard`).
- Manager-triggered complete member and role refresh through Discord REST (`refreshmembers`).
- Optional live member, role and departure tracking with Server Members Intent.
- Custom server text-command prefixes (`prefix`).
- Excluding individual members from server statistics (`block`).
- Restoring excluded members to server statistics (`unblock`).
- Listing members excluded from server statistics (`blockedmembers`).
- Server-wide command enable/disable controls (`toggleservercommand`).
- Channel-level enable/disable controls for individual commands or all commands (`togglecommand`).
- Role-based inclusion in server statistics (`allowedroles`).
- Role-based exclusion from server statistics (`blockedroles`).
- Bot-management role configuration (`botmanagementroles`).
- Bot-activity eligibility thresholds for server statistics (`fmbotactivitythreshold`).
- Observed server-activity eligibility thresholds for statistics (`serveractivitythreshold`).

### Artist crowns

- Artist crown claims for the highest-playing eligible cached server listener (`crown`).
- Viewing a server member's artist crowns (`crowns`).
- Server crown-count leaderboards (`crownleaderboard`).
- Minimum artist-play thresholds for crowns (`crownthreshold`).
- Crown eligibility role restrictions (`crownroles`).
- Recent observed server-activity requirements for crowns (`crownactivitythreshold`).
- Blocking individual members from earning crowns (`crownblock`).
- Listing crown-blocked members (`crownblockedmembers`).
- Removing an individual artist crown and its history (`killcrown`).
- Removing every crown and its history in a server (`killallcrowns`).
- Removing crowns held by a Sonosphere username (`removeusercrowns`).
- Server crown enable/disable controls (`togglecrowns`).
- Automatic crown seeding from eligible server listeners (`crownseeder`).
- Removal of automatically seeded crowns (`killallseededcrowns`).
- Artist crown ownership history (`crownhistory`).

### Charts, artwork and music metadata

- Album-cover collage generation with selectable dimensions and periods, up to 225 cells (`chart`).
- Artist-image collage generation with selectable dimensions and periods, up to 225 cells (`artistchart`).
- Optional chart titles.
- Optional chart play counts.
- Skipping missing chart artwork and backfilling from available candidates.
- Artist filtering for album charts.
- Artist iceberg images ranked by actual Sonosphere listener popularity (`iceberg`).
- Receipt images of top cached tracks (`receipt`).
- Monthly listening-history graph images (`graph`).
- Artist-country listening maps with dark, light, ocean and synthwave themes (`countrychart`).
- Album-cover lookup for a specified or latest album (`cover`).
- Sonosphere artist-tag lookup (`genre`).
- MusicBrainz artist-country lookup (`country`).
- Top artist tags weighted by cached plays (`topgenres`).
- Top artist countries weighted by cached plays (`topcountries`).
- Configurable AI commentary on cached music taste through an OpenAI-compatible provider (`judge`).
- Public Discogs account linking and link management (`discogs`).
- Public Discogs record-collection browsing (`collection`).
- Discogs collection filtering by artist, title and format.
- Per-request private Discogs collection access using a personal token supplied through the dedicated private slash option, without storing the token.
- Optional Discogs collection minimum, median and maximum value display with an authorized per-request token (`discogs value on|off`).

### Lyrics and service links

- Lyrics lookup through lrc.red for an explicit or latest track, with source attribution (`lyrics`).
- Spotify search links for a current or specified track (`spotify`).
- Apple Music search links for a current or specified track (`applemusic`).
- YouTube search links for a current or specified track (`youtube`).
- Genius lyrics-search links for a current or specified track (`genius`).
- Rate Your Music album or artist search links (`rateyourmusic`).

### Games

- Artist-name jumble games drawn from cached listening history (`jumble`).
- Pixelated album-cover guessing games drawn from cached listening history (`pixel`).
- Progressive game hints.
- Jumble reshuffling.
- Manual game stopping with answer reveal.
- Per-player win statistics for each game.
- Channel-message guesses with case- and punctuation-insensitive answer matching.

### Featured listeners and scheduled posts

- Hourly global featured-listener and album rotation among eligible active listeners (`featured`).
- Global featured-selection history (`featuredlog`).
- Manager-configured hourly or daily server featured-listener and album rotation (`serverfeatured`).
- Current server featured-listener and album display (`showserverfeatured`).
- Server featured-selection history (`serverfeaturedlog`).
- Featured webhook creation for a channel (`addwebhook`).
- Posting the current global featured selection to a saved channel webhook (`testwebhook`).
- Scheduled weekly or monthly server artist, album or track reports (`autoposter`).
- On-demand previews of scheduled reports (`autoposter now`).
- Disabling scheduled reports (`autoposter off`).
- Scheduled reports based on the previous complete UTC calendar week or month.

### Optional music-bot scrobbling

- Per-user opt-in, disable and integration-readiness status (`music-scrobbling`).
- Trusted producer allowlisting through `MUSIC_BOT_IDS`.
- Verified `sono-music/v1` Now Playing message handling.
- Automatic Sonosphere scrobbling for eligible authorized listeners sharing the producer's voice channel and not deafened.

### Optional Spotify remote control

- Private Spotify connection, status and disconnection (`spotifyremote`).
- Spotify OAuth authorization with encrypted stored credentials.
- Spotify playback resume or track playback from a URL, URI or search (`spotifyremote` action `play`).
- Adding a Spotify track to the playback queue (`spotifyremote` action `queue`).
- Pausing active Spotify playback (`spotifyremote` action `pause`).
- Skipping to the next Spotify track (`spotifyremote` action `skip`).
- Returning to the previous Spotify track (`spotifyremote` action `previous`).
- Saving a specified or currently playing track to Spotify (`spotifyremote` action `like`).
- Removing a specified or currently playing track from Spotify saved tracks (`spotifyremote` action `unlike`).

### Help and operation

- Bot reachability checks (`ping`).
- Command discovery and usage help (`help`).
- Bot and Sonosphere information (`info`).
- Cached account and listening totals (`status`).
- Missing-listening-data guidance (`outofsync`).
- Frequently asked questions (`frequently-asked`).
- Case-insensitive mention-command names and flexible whitespace.
- Persistent SQLite storage for accounts, preferences, history and bot state.
- Automatic `.env` loading with existing environment variables taking precedence.
- Bulk global slash-command registration with an option to skip unchanged registrations.
- Configurable Sonosphere request pacing and server rate-limit cooldowns.
- Deferred slash responses for network-backed commands.
- Pure-Go SQLite support without a C compiler or system SQLite dependency.
