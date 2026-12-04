# Telegram ↔ Mattermost Bridge in Go

[Русский](README.md) | **English**

A standalone Go implementation of a bidirectional bridge between one or more
Telegram group ↔ private Mattermost channel pairs. It is compatible with the
SQLite schema used by the earlier Python version and can continue from its
offsets, checkpoints, thread links, and reaction state.

```text
Telegram long polling ─┐
                      ├→ Gateway.Accept(event) → SQLite inbox/outbox → delivery worker
Mattermost WebSocket ──┘                         ↕ message/thread/reaction links
```

`Gateway` is a deep module with a single `Accept` entry point. Adapters only
normalize external events and perform delivery; deduplication, retries, the
durable outbox, threads, edits, and reactions stay inside the Gateway.

## Features

- a standalone message starts a new conversation, while a reply preserves the thread;
- author prefixes such as `Anton: ` are italicized on both platforms, while the
  message continues in regular text on the same line;
- text, photos, documents, video, audio, voice messages, animations, and Telegram albums;
- if Telegram rejects a photo with `PHOTO_INVALID_DIMENSIONS`, the bridge sends the original image as a document, preserving the conversation link without repeating text already delivered;
- Telegram `rich_message`: text, headings, nested lists, code, quotations, and tables
  become safe plain text preserving structure, including edits and reply quotes;
- multiple Mattermost attachments are sent sequentially, with at most five files per post;
- safe escaping of Mattermost Markdown and all external `@mentions`;
- silent editing of an already linked text message;
- deleting a Mattermost post deletes every linked message created by the bridge
  in Telegram, without a separate notification (subject to Telegram's 48-hour limit);
- bidirectional reactions for `👍`, `👎`, `❤️`, `🔥`, `🎉`, `✅`, `👀`, and `😂`;
- Telegram author name and avatar through Mattermost post overrides when the server allows it;
- multiple independent channel pairs through `BRIDGE_PAIRS`;
- SQLite WAL mode, durable inbox/outbox, deduplication, and dead letters;
- retries for network errors, `429`, and `5xx`, honoring `Retry-After` and using
  exponential backoff capped at five minutes;
- Mattermost REST catch-up with a five-minute overlap after a WebSocket disconnect;
- JSON logs that exclude tokens and message bodies;
- `/healthz` and `/readyz`; readiness degrades when an adapter is unavailable or
  the oldest queued job is more than ten minutes old.

Telegram lets a bot place only one reaction on a message, so Telegram shows the
most recent active reaction. Mattermost keeps every supported reaction at the
same time; technically, those reactions belong to the bridge bot.

Embedded media in `rich_message` are not supported yet. These messages and unknown
formats receive an `unsupported` status in `inbox_events`; partial content is not
delivered. Only identifiers, `route_id`, `content_type`, and `diagnostic_reason`
are retained; the body is removed. Logs emit `unsupported_event` without content.
This is a diagnostic status, not a successful delivery or a retry job. Telegram's
offset advances after diagnostics are persisted so an unknown message cannot
block subsequent updates. Inspect diagnostics with read-only SQL:

```sql
SELECT event_id, source_message_id, route_id, content_type, diagnostic_reason
FROM inbox_events WHERE status = 'unsupported' ORDER BY received_at_ms DESC;
```

## Configuration

```bash
cp .env.example .env
chmod 600 .env
```

Required variables:

| Variable | Purpose |
|---|---|
| `MM_URL` | Mattermost HTTPS URL |
| `MM_BOT_TOKEN` | Token for a dedicated Mattermost bot account |
| `MM_CHANNEL_ID` | Mattermost channel for a single pair |
| `TG_BOT_TOKEN` | Telegram bot token |
| `TG_CHAT_ID` | Telegram group or supergroup ID for a single pair |
| `DB_PATH` | SQLite path; `/data/bridge.db` in Compose |

For multiple pairs, `BRIDGE_PAIRS` replaces `MM_CHANNEL_ID` and `TG_CHAT_ID`:

```env
BRIDGE_PAIRS=[{"id":"default","tg_chat_id":-1001111111111,"mm_channel_id":"channel_a"},{"id":"customer-b","tg_chat_id":-1002222222222,"mm_channel_id":"channel_b"}]
```

Keep the `default` ID for an existing pair so it continues using its checkpoint.
By default, the Mattermost author's name is forwarded to Telegram. To anonymize
the Mattermost → Telegram direction for one pair, set
`"mm_to_tg_author_mode":"hidden"`; the reverse direction is unchanged:

```env
BRIDGE_PAIRS=[{"id":"default","tg_chat_id":-1001111111111,"mm_channel_id":"channel_a"},{"id":"customer-b","tg_chat_id":-1002222222222,"mm_channel_id":"channel_b","mm_to_tg_author_mode":"hidden"}]
```

Disable Privacy Mode through `@BotFather` and add the bot to the group again, or
make it an administrator. The bot must be an administrator to receive reaction
events. The Mattermost bot account should belong only to the required team and channels.

## Running the bridge

Check tokens, IDs, channel membership, and SQLite write access:

```bash
docker compose build
docker compose run --rm bridge doctor
```

The first initialization of a new database intentionally drops pending Telegram
updates and sets the Mattermost checkpoint to the current time:

```bash
docker compose run --rm bridge init
docker compose up -d
```

Running `init` again is rejected. Use `init --force` only for an intentional
checkpoint reset.

```bash
curl --fail http://127.0.0.1:8080/healthz
curl --fail http://127.0.0.1:8080/readyz
docker compose logs -f bridge
```

After startup, you can send one clearly marked test message in each direction
through the durable pipeline:

```bash
docker compose run --rm bridge smoke --confirm
```

Without Docker:

```bash
go run ./cmd/bridge doctor
go run ./cmd/bridge init
go run ./cmd/bridge run
```

## Migrating from the Python version

The Go and Python implementations use the same migrations 1–2. Never run both
processes at the same time with the same Telegram token or SQLite database.

1. Confirm that `/readyz` on the Python version reports an empty active queue.
2. Stop the Python container and back up `bridge.db` together with its WAL/SHM files.
3. Copy `.env` without printing its secrets.
4. To keep using the previous Docker volume, start with the production override:

   ```bash
   docker compose -f compose.yaml -f compose.production.yaml build
   docker compose -f compose.yaml -f compose.production.yaml run --rm bridge doctor
   docker compose -f compose.yaml -f compose.production.yaml up -d
   ```

Do not run `init` during migration. To roll back, stop the Go Compose project and
start the previous Python Compose project again; the database schema and message
links remain compatible.

## Development and verification

```bash
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/bridge
```

Tests use temporary SQLite databases and local fake HTTP/WebSocket endpoints; no
real credentials are required.

## Delivery guarantees

Each event and checkpoint is committed atomically before the Telegram offset or
Mattermost checkpoint advances. After successful delivery, the payload is removed
from SQLite while IDs, status, and message links remain. Delivery is at least once:
a crash in the narrow interval between an external send and recording its result
can theoretically create one duplicate.

Editing file attachments, custom or paid emoji, interactive polls, synchronous
deletion of messages created by other Telegram users, and rebuilding Mattermost
reaction state from history are outside the current version.

## License

This project is distributed under the [MIT License](LICENSE).

## Rocket.Chat ↔ Mattermost

The Rocket.Chat adapter shares the gateway, durable queue and message links.
Deploy it as a separate container with its own database to leave an existing
Telegram deployment unchanged. Each Mattermost channel belongs to one route.

Copy `.env.rocketchat.example` to `.env.rocketchat` and fill in credentials and
room/channel IDs. Both service accounts must be channel members. Manual messages from the
Rocket.Chat credential account are supported: only bridge-owned copies are
suppressed, using persisted identifiers rather than author identity alone.

```sh
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml build
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml run --rm bridge doctor
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml run --rm bridge init
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml run --rm bridge smoke --confirm --route rocketchat-test
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml up -d
```

Readiness: `http://127.0.0.1:8081/readyz`. Run smoke only while the worker for
that database is stopped; it delivers in both directions and cleans up its own
messages. `doctor`, `init` and `smoke` accept `--route ID`. A Rocket.Chat-only
initialization requires no Telegram token and does not reset Telegram's offset.
History before initialization is excluded. Roll back by stopping only this
Compose project. Never share one SQLite database between worker processes.

Includes text, photos/files, captions, threads, silent text edits, deletion of
bridge-owned copies, and reactions with matching emoji shortcodes. Authors appear as italic prefixes
in both directions. Reactions are aggregated under the service account, not per
participant. Rocket.Chat reactions have no fixed allowlist: standard and custom
codes (`handshake`, `ping_pong`, `clap`, etc.) are forwarded when the target
supports them. Codes contain lowercase ASCII letters, digits, `_`, `-`, `+`,
and are limited to 64 bytes. Existing `thumbsup` → `+1` and `thumbsdown` → `-1`
aliases remain compatible. Custom emoji images are not copied; identical names
may have different images. Explicit unknown-emoji API responses are logged as
`reaction_unsupported` without message content and do not block other reactions.
Permission errors, rate limits and network failures retain normal outbox handling.
Telegram's reaction set is unchanged. Existing reactions use the new rules when
the source message is next reconciled; full history is not automatically replayed.
Deleting a copy never deletes the original. Roots with replies remain
as deletion placeholders; obsolete chunks of shortened text edits remain as
continuation placeholders to preserve replies. Attachment replacement on edit,
E2EE, polls and personal account mapping are outside this module's scope.

Rocket.Chat uses DDP WebSocket events and periodic REST `chat.syncMessages`
recovery with a five-minute overlap and durable checkpoints. Deletion requires
permission to delete own messages and workspace settings that allow it; the
bridge does not grant itself bypass permissions. API compatibility checked on 8.9.
Delivery remains at-least-once. Text uses a stable client `_id`; upload retries
look for an already confirmed file message in the thread. A crash between a
Mattermost send and persisting its result may still produce a duplicate.
Keep real endpoints, route IDs and credentials exclusively in private env files.

Mattermost Markdown is converted to the Rocket.Chat dialect: bold, italic,
strikethrough, quotes, lists, links, inline and fenced code. Files sent using
Reply stay in the corresponding thread. Allowed attachment MIME types and
sizes depend on Rocket.Chat server settings.

When the credential account is also used manually, identical reactions by that
same account cannot be attributed independently. Use a separate account for
conversation if independent reaction ownership is required.

### Rocket.Chat recovery and delivery ordering

Source snapshots, versions, reaction changes and outbox jobs commit in one SQLite
transaction. Replayed and stale snapshots do not create new deliveries. Recovery
resolves parents before replies, including parents on other history pages. A
Mattermost post created and edited during downtime is created from its current
snapshot, including its initial attachments. A file metadata lookup failure defers
acceptance of the snapshot until a successful retry.

For RC routes, Mattermost posts are also reconciled through REST every 30 seconds
using a separate watermark. An independent reaction scan handles at most 50
linked posts per route per pass, with a durable cursor. Large histories take
multiple passes. Telegram keeps its existing ingestion policy.

Four workers serve independent conversations; each conversation has a shared
ordering lane for both directions. Attachment-bearing deliveries share one slot
to avoid multiplying in-memory file data. Waiting uploads do not occupy text
workers. Replies and reactions to newly visible copies wait for their links to commit.
Source deletion tombstones prevent buffered socket snapshots from resurrecting
previously deleted messages.

Long messages split at the Markdown structure: code, quotes and emphasis are
rendered independently for every part. Oversized tables and unusual blocks fall
back to readable literal text. Migrations run at startup; back up SQLite before
upgrading. Do not rerun `init` for an upgrade.

### Channel mapping web panel

`bridge admin` serves a Russian-language panel for Telegram and Rocket.Chat.
It lists mappings and bridge availability, adds/edits routes, checks bot access
before saving and rejects Mattermost channels already assigned to another
connected instance. Writes fail closed if any instance cannot be queried.
Platform and control credentials stay server-side.

For each bridge, add `compose.control.yaml` to its Compose command and provision
`admin-private/control-token` with at least 32 random characters, readable by UID
999 only. The panel connects over the bridges' Docker networks; it has no Docker
socket or access to their environment files.

In the panel directory, provision a private `admin-private` directory containing
`backends.json` (see `admin.backends.example.json`), each backend's control token,
and a `password` file with at least 32 random characters. Set
`TELEGRAM_BRIDGE_NETWORK` / `ROCKETCHAT_BRIDGE_NETWORK` to your existing Compose networks;
both variables are required. Replace `telegram-worker`
and `rocketchat-worker` in `backends.json` with the actual container DNS names
or network aliases reachable from the panel. Start `docker compose -p bridge-admin -f compose.admin.yaml up -d --build`.
Forward `ssh -N -L 8082:127.0.0.1:8082 your-server`, then open
`http://127.0.0.1:8082` with username `admin` and the private password. The port
binds to loopback only; do not expose it directly to the internet. Control APIs
require a separate Bearer token and browser writes enforce same-origin requests.

Existing environment routes seed a durable SQLite catalog once. Subsequent
changes use SQLite, not manual env edits. Back up the database to preserve routes,
thread links and the change audit. Saving checks the catalog revision, validates
access and joins the old processing generation before starting the new one.
Renaming or changing author visibility preserves threads. Remapping a destination
creates a fresh route identity and starts ingestion from that point, retaining
old links in their old namespace. Pending deliveries block remapping. Other
checkpoints and the Telegram offset are preserved.

This initial panel has one administrator password and requires channel IDs.
Route deletion, bot/credential management, automatic Telegram group discovery
and multiple concurrent panel instances are not supported. Access checks verify
API access and membership without sending a test message; Telegram Privacy Mode
still needs to be configured separately. Keep real mappings and secrets out of
Git and image build contexts.


### Emoji catalog and enrichment

Open **Эмодзи / Emojis** (`/emoji.html`) in the control panel and select a
Rocket.Chat worker. The catalog lists custom emojis on both servers, persisted
mappings, and a bundled reference of 2,628 standard Unicode symbols. Matching
codes are retained; known alternative names for the same symbol are translated
automatically. Custom names take precedence over standard aliases. Telegram's
reaction set stays unchanged.

Use **Preview**, then **Import and link**. Images are compared after normalization,
not just by name. An identical image reuses the existing emoji. New images use a
separate `rc_name_<hash>` or `mm_name_<hash>` code, with conflicts shown before
confirmation. Existing emojis are never overwritten. Custom emojis belong to
workspaces, so a mapping applies to all channels of the selected worker and works
in both directions.

Imports require an explicit button click, `manage-emoji` in Rocket.Chat, and
permission to create custom emojis in Mattermost. The bridge never grants itself
additional rights. Confirmed Rocket.Chat permission denials disable uploading;
other API denials are shown without exposing tokens or upstream response bodies.

Supported images: PNG/JPEG up to 1 MiB and 1024×1024, normalized to PNG up to
128×128; GIF up to 128×128 and 128 frames, preserved as animation. SVG, arbitrary
external image URLs and redirects are rejected. Previews pass through the
panel's authenticated proxy; service credentials never reach the browser.

Imports persist a `pending` record in SQLite `sync_state` under the versioned
`emoji_mappings:v1` key, upload and verify the image, then activate the mapping.
Retries recover the same operation without duplicate uploads. Pending records
are not used for reactions. Mappings are scoped to the two server addresses and
survive restarts. Existing reactions use new mappings on their next reconciliation;
messages are not reposted and checkpoints are not reset. Replacing an already
mapped image needs separate review; existing code pairs are not overwritten.

Reproduce the standard-name reference with `scripts/generate_emoji_aliases.py`.
Pinned sources and third-party licenses are in `third_party/emojis/`. Actual
standard emoji availability depends on the destination server version.

Custom overrides named `thumbsup`/`thumbsdown` require a unique name: these legacy aliases are reserved for 👍/👎 in persisted bridge history.
