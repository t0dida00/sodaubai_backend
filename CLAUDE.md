# Sổ Đầu Bài (Sodaubai) backend — architecture

The Go API behind Sổ Đầu Bài (Sodaubai; formerly Dramadar, the name the Go module and folder still carry): it crawls "drama" posts (accusations, controversies, breaking news) from the tracked social media groups, labels and analyzes them, lets editors review them, and serves the published ones. One Go module, PostgreSQL. The UI is a separate service, the Next.js app in `../dramarada` (it has its own `CLAUDE.md`); browsers never call this API directly, only that app's server does.

`README.md` holds the reference details (every endpoint, env variable and rule). This file is the map and the rules to work by.

## Commands

```bash
make db-up       # Postgres in docker compose, port 55432
make migrate     # apply pending migrations
make run         # API on :8080 with the crawler (CRAWLER_ENABLED=true); reads .env
make generate    # sqlc: after editing internal/db/queries/*.sql or a migration
make lint        # gofmt + go vet
make test        # go test -race ./... (needs make db-up; each test gets a fresh migrated database)
make seed        # DEV ONLY: resets the database with the frontend's mock data
make editor EMAIL=… NAME=…   # create an editor account
make crawler-login BOT="…"   # log a bot account in, in a browser window
make crawl [GROUP=<id>]      # one crawl pass, as a separate process
```

After every change: `make lint` and `make test` must pass. After a change to SQL or a migration: `make generate` first.

`.env` (git-ignored, mode 600) holds local secrets and settings; the Makefile exports it. Never print, log or commit its values.

## Stack

- **Go** (standard `net/http` with `ServeMux` patterns; no web framework), `log/slog` JSON logs.
- **PostgreSQL** through **pgx**; queries are written in SQL (`internal/db/queries/*.sql`) and compiled by **sqlc** into `internal/db/sqlc` (generated: never edit by hand).
- **goose** migrations, embedded (`internal/db/migrations/NNNNN_name.sql`, currently 00001–00020). A schema change is always a new migration, never an edit of an applied one.
- **Chrome** (driven by the crawler) for the Facebook session; **TypeSafe Jev** (relevance) and a **Hugging Face** hosted model (analysis) over plain HTTPS clients (`internal/jev`, `internal/hf`).

## Structure

Packages are organized **by feature**. Dependencies point one way: `cmd → api → features → httpx/db`.

```
cmd/
├─ api/          # the HTTP API and every background loop; wiring only, no logic
├─ crawler/      # the crawler as its own process: `login`, `run` (never together with CRAWLER_ENABLED on one machine)
├─ editor/       # create editor accounts / reset passwords
├─ migrate/      # apply migrations          seed/  # dev only: load testdata/mock
internal/
├─ config/       # env → Config (validated)
├─ server/       # http.Server lifecycle, graceful shutdown
├─ api/          # root handler: mounts every feature under /api/v1; contract tests against testdata/golden
├─ httpx/        # Router (prefix), JSON/Error/Respond, Problem errors, Logging/Recover middleware
├─ csvx/         # CSV downloads for the admin: UTF-8 BOM, header line, formula cells made inert (Safe)
├─ db/           # pgx pool, migrations/, queries/ → sqlc/, dbtest/ (fresh database per test)
│
│  # public API
├─ post/         # list/search, detail (content, author, media with fallback addresses), related, ids
├─ textmatch/    # Vietnamese keyword matching (port of the frontend's src/lib/text.ts)
├─ group/        # GET /meta: tracked groups, last update, topics that have posts, keywords from posts
├─ searchlog/    # anonymous search keywords: POST /search-log, top keywords, retention purge
├─ keyword/      # post_keywords (first subject kind of each published post: the home page's "Đang hot") + keyword_clicks: POST /keyword-clicks
├─ takedown/     # takedown requests: POST /takedown-requests (public form), admin list and decisions, 90-day purge
├─ postrequest/  # posts suggested by the public ("Đề xuất vụ việc"): POST /post-requests (link, optional note/name/email), admin list (paged) and bulk decisions; anti-spam: 10/visitor/day, 500 open at most, a waiting link kept once, a hidden `website` trap field, one Telegram notice an hour; dismissed after 24h, purged 48h after handling
├─ mediastore/   # our own copies of crawled images/videos; GET /media/{key}
├─ health/
│
│  # admin API (Bearer session)
├─ auth/         # editors, password login, sessions, login rate limit, Require middleware
├─ review/       # posts by state with filters, manual drafts, edit, state changes, news links, audit log, purge of rejected and revoked posts
├─ dashboard/    # numbers, alerts, charts, review queue
├─ topic/       # topics editors added on top of post.Categories: GET /admin/topics, POST /admin/topics {label} → slug
├─ channel/      # tracked groups ("kênh nguồn"): list/add/edit/pause, crawl state, CSV import (import.go: all or nothing, bot by name)
├─ newssource/   # news sites ("kênh báo chí"), CSV import (import.go: all or nothing)
├─ bot/          # crawler accounts: label + secret name only; CSV export and import (csv.go: all or nothing, imported accounts paused)
├─ automation/   # worker heartbeats + pipeline runs (Recorder)
├─ setting/      # runtime settings (key/value jsonb merged with defaults)
├─ monitor/      # Monitor: crawl log (automation_runs) + activity log (audit_log), read only; filtered by status (outcome / action kind) and date range; CSV export of either (export.go)
├─ notify/       # Telegram messages to the editors, each event once (notifications_sent)
├─ crawlreport/  # Telegram report of every crawl: failure at once; new posts once labelled (counts per label + relevant titles and links)
├─ alerts/       # every 5 min: channels failing 3 crawls in a row, relevant drafts about to expire → notify
│
│  # ingestion
├─ crawler/      # Facebook group, page or profile feed → drafts (and the channel's avatar); schedule, "Quét ngay" queue, bot login
├─ classifier/   # relevance label of new drafts, with jev/
├─ analysis/     # duplicates, topics, location, participants of new drafts, with hf/
└─ seed/         # loads mock data (cmd/seed and tests)
testdata/        # mock data + golden responses exported from the frontend's mock API
tools/export-mock/   # regenerates testdata from a running frontend
data/            # local media store (git-ignored)
```

Adding a feature: `internal/<feature>/` with `model.go` (JSON types), `service.go` (rules), `store.go` when it needs one, `handler.go` (`Register(r *httpx.Router, …)`: parse, call the service, respond), tests next to each file; SQL in `internal/db/queries/<feature>.sql`; mount it in `internal/api/api.go` and build it in `cmd/api`. Split a package into files as it grows, not into sub-packages.

## A post's life

```
crawler ──► posts (state draft) + media rows (the source's addresses)
              │
                            ├─ classifier  (every 15s)   posts.relevance = relevant | irrelevant | unknown
              ├─ analysis    (every 15min) duplicate_of, categories + tags, location, participants
              ▼
editor (admin API): publish │ reject (deleted for good after 48h) │ later: take down (state removed)
              ▼
public API: only state = published
              └─ mediastore (every 30s) copies the published post's images/videos → media.stored_key
```

A crawled post is **one row** in `posts` (no separate raw table since `00009_merge_raw_posts`). States and allowed changes live in `internal/review` (mirrored by `STATE_TRANSITIONS` in the frontend).

### Background loops (all started in `cmd/api/main.go`)

| Loop | When it runs | Needs | What it does |
|---|---|---|---|
| `crawler.Loop` | checked every minute | `CRAWLER_ENABLED=true`, Chrome, a logged-in bot | Crawls the channels that are due, and at once the ones asked for with "Quét ngay" |
| `mediastore.Loop` | every 30s; sweep hourly | `MEDIA_DIR` not `off` | Downloads the media of **published** posts not copied yet; deletes files of deleted posts |
| `classifier.Loop` | every 15s | `TYPESAFE_API_KEY` | Labels drafts not judged yet |
| `analysis.Loop` | at start, then every 15 min | `HF_TOKEN` | Duplicates, then topics/location/participants |
| `review.RejectStaleLoop` | every 10 min | — | Rejects crawled drafts no editor handled within 24 hours |
| `review.PurgeRejectedLoop` | hourly | — | Deletes posts rejected or revoked (removed) more than 48 hours ago |
| `searchlog.PurgeLoop`, `keyword.PurgeLoop` | every 6h | — | Delete search keywords and keyword clicks past the retention setting |
| `alerts.Loop` | every 5 min | `TELEGRAM_BOT_TOKEN` + `TELEGRAM_CHAT_ID` | Telegram: channels failing 3 crawls in a row, relevant drafts expiring within 4h (at most every 2h) |
| `takedown.PurgeLoop` | hourly | — | Deletes takedown requests 90 days after they were handled (open ones are never closed automatically) |
| `postrequest.PurgeLoop` | every 10 min | — | Dismisses post suggestions left open for 24 hours (by the system), deletes suggestions 90 days after they were handled |

### Crawler (`internal/crawler`)

- A person logs each bot account in, in a visible Chrome window (`make crawler-login` or the admin's "Log in"); the session stays in the profile folder on this machine (`~/.dramadar/crawler-profiles`).
- **Several accounts can be logged in at once** (changed 2026-12-10; it used to be one at a time). `Service.busy` is an `RWMutex`: a crawl pass takes the **write** side, so it drives the browser alone, while a login takes the **read** side, so logins run side by side but never beside a pass. On top of that `claimWindow`/`releaseWindow` keep **one window per profile** (a profile cannot be opened twice: `msgLoginOpen`) and at most `MaxLoginWindows` (**10**: each headed Chrome costs a few hundred MB and they share the one screen; `msgTooManyLogin`). A login asked for while a pass is running is refused at once with `msgBusy` (`TryRLock`, no queueing). Each admin row has its own waiting state, so the windows are asked for independently.
- **Schedule**: the crawler runs **around the clock** (changed 2026-12-10; until then it started at 05:00 and stopped at midnight). Each day's slots are counted from **midnight Vietnam time**, one every `tracked_groups.crawl_interval` — **2 hours by default**, set per channel in the admin — so a channel on the default is read **twelve times a day** (00:00, 02:00, … 22:00). A channel is due when it was not crawled since the latest slot that has passed, which keeps the pace even if a pass is missed; a crawl an editor asked for (`crawl_requested_at`) runs at any time, due or not. The rule is in SQL: `ListCrawlTargets`.
- A pass opens the group feed newest first, reads the posts from the JSON the page loads (`Extract`: text, time, author's name, photos, videos given as a plain file address) and inserts the new ones as drafts (`fb-<post id>`; unique per group and post, so crawling again never duplicates; a post stored without an author gets it when seen again).
- **Every crawl reads the last `Window` (3 hours)** (`postedSince`, `since`), whether or not the channel was crawled before: a channel left alone for days brings in the last three hours, not its whole feed. Older posts in the feed are never stored, and a post already stored is not stored twice. The window is wider than the default interval on purpose — an hour of overlap means a post written between two crawls is not missed, and a missed pass leaves no gap. Earlier rules: until 2026-12-10 "written today" (Vietnam calendar day), which dropped a post written at 23:59 as soon as the next crawl ran after midnight, then briefly "since the previous crawl less an hour", which let a missed pass lose posts.
- **Nothing waits for ever** (added 2026-12-10, after a pass stalled on production): one channel may take `ChannelTimeout` (**5 minutes**) — `runWithTimeout` gives up on a browser that stops answering, records the channel as failed and the pass carries on with the next one. And a pass waits at most `LockWait` (`LoginWait` + 1 minute) for the open login windows before it skips its turn and leaves the crawl to the next tick, so a window nobody closes cannot block crawling for good. Tests shorten both through `Service.channelTimeout` / `Service.lockWait`.
- **"Last crawled" is when the crawl ended** (fixed 2026-12-11, after the Channels table and the crawl log disagreed about the same crawl): `MarkChannelCrawled` used to run inside `crawl()`, right after the feed was read, so the channel's column stood minutes ahead of the crawl log's own row and could show a time belonging to a crawl still running. It is now written in `run()`, beside the run's `finished_at`. A **failed** crawl moves it too, on purpose: the schedule reads this column to decide what is due and a pass runs every `ScheduleEvery` (a minute), so leaving it behind would retry a broken channel every minute for the rest of its two-hour slot — exactly how a channel whose browser hangs would crowd out the others. `MarkBotUsed` stays with the read itself, since it records that the account opened a browser.
- **"Check login" tests an account's session** (added 2026-12-11): `POST /admin/bots/{id}/check` → `Service.CheckBot` opens the platform's own home page with that account's stored profile and reports whether it is still logged in (`CheckResult`). It answers a question an editor otherwise learns only when the next crawl fails, since a session can expire or hit a checkpoint at any time. Nothing is crawled and no post is stored. It takes the **read** side of `busy`, like a login, so several checks may run at once but never beside a pass, and it claims the profile's window (`claimWindow`) because one profile cannot be opened twice. An account the platform refuses is stopped exactly as a crawl would stop it (`StopBot`, `error` or `checkpoint`), so the admin and the next pass agree; an account that answers is **left as it is** — the button reports, it does not activate, because reactivating a stopped account is a person's decision. It checks **both platforms** (`checkedPlatforms`: Facebook, then Threads), because one browser profile holds one Meta session that both read — a crawl reads Facebook while "Check" on a post request reads Threads, so either can be the one refused, and a check that stopped at Facebook would call such an account healthy. `CheckResult.Platforms` carries what each answered; the first refusal stops the account and the second platform is not opened. Opening the platform and reading the page takes far longer than the server's 15s `WriteTimeout` (around 25-30s in practice, since the fetch scrolls the feed), so the route extends its own write deadline to `CheckWait` (2 minutes) the way the login route does; without it the server cut the connection mid-check and the admin read "Cannot reach the data server" while the check was in fact succeeding (fixed 2026-12-11). `CheckBot` puts the same `CheckWait` on its context, so a browser that hangs ends the check by itself: a crawl has `ChannelTimeout` to stop it, a check has no pass behind it.
- **Threads: one post at a time** (added 2026-12-11): there are no groups on Threads, so a post there stands on its own and nothing is crawled on a schedule. The link is judged **before any browser starts** (`PlatformOf` names the site, then the `checkPlatforms` setting says whether it may be read): a link on another site, or on a platform an editor turned off, is refused at once rather than after half a minute of fetching. An editor presses **"Check"** on a post request whose link is a Threads post; `POST /admin/threads/read` → `Service.ReadThreadsPost` opens that one address with a bot account's session and stores the post as a **draft**, which the classifier and the analysis agents then take up exactly as they take up a crawled one — nothing here judges the post. A Threads page carries no content for a signed-out reader (every post is loaded by the page's own code), which is why it goes through the browser at all. `ParseThreadsURL` accepts only `/@user/post/<code>` on threads.com or threads.net and stores the address without its query, since a shared link's parameters say who shared it; `ExtractThreadsPost` reads Meta's Instagram-shaped JSON (`caption`, `taken_at`, `user.username`, `image_versions2`, `video_versions`, `carousel_media`) and takes **only** the post whose shortcode is in the address, so a reply under it is never mistaken for it. Posts are stored as `th-<code>` with `origin: "manual"`, and reading the same link twice gives the first draft back instead of a second one. Threads serves its media from Instagram's servers, so `mediastore.SourceHosts` allows `cdninstagram.com` beside `fbcdn.net`.
- **"Check" runs in the background** (added 2026-12-11): reading a post takes about half a minute, so `POST /admin/post-requests/{id}/check` only records the wish (`check_requested_at`, migration `00028_post_request_check`) and answers 202 at once; `postrequest.CheckLoop` takes the oldest waiting check (`FOR UPDATE SKIP LOCKED`), reads it through the crawler and writes back `post_id` or `check_error`. One at a time, because a read drives a real browser. A press on a request already waiting or being read changes nothing. `POST /admin/post-requests/check` ("Check all") records the read for every **open** request not waiting, being read, or read once, and answers how many it queued; the list carries that number as `checkable` so the button's count matches what pressing it does. It is registered before the `{id}` route so "check" is never read as an id. **Reading one Facebook post** (`crawler.Service.ReadFacebookPost`, `internal/crawler/facebook_post.go` + `facebook_fetch.go`) opens that one address with the account the editor chose (`check_bot_id`, migration 00030) and stores it as a draft, as the Threads reader does; the post is filed under its own channel when `FindChannelByOwner` finds one, otherwise under `facebook-links` (migration 00029). `NeedsBot` says a Facebook link needs that choice and a Threads one does not. The two channels standing for a platform rather than a group carry no address, which is how `ListGroupsWithPostCounts` and `CountChannels` keep them out of the public site and the dashboard. **A link nothing can read is refused at the press** (`crawler.Service.CheckReadable`, settings only, no browser): a single press answers with the reason, and "Check all" leaves it out of the queue so the button's count is what it actually starts. Checks left claimed by a restart are put back in the queue when the worker starts. The admin follows it as it follows a crawl: the row shows "Waiting to read…" / "Reading the post…" in place of the button, then the reason it failed or a link to the draft.
- **A decided draft settles its request**: publishing or rejecting a post closes, in the same transaction, every open request whose `post_id` is that post (`ClosePostRequestsOfPost`: published → `done`, anything else → `dismissed`). The suggestion leaves the Open tab by itself, since there is nothing left for an editor to decide (decided 2026-12-11).
- **Which links may be checked** (`Settings.CheckPlatforms`, added 2026-12-11): the platforms "Check" may read a suggested post from, ticked in Cài đặt → "Crawling and data". `setting.Platforms` is the list the crawler can read at all (`facebook`, `threads`); a value outside it is refused by `Validate`. Both are on by default. Facebook links are recognised and allowed but **not read yet** — "Check" says so plainly instead of failing.
- **The Threads channel** (migration `00027_threads_channel`): `posts.group_id` is NOT NULL, so Threads posts are gathered under one channel, `threads`, standing for the platform. It is never crawled (`ListCrawlTargets` only takes `platform = 'facebook'`, and it has no bot account) and it is **not public**: `ListGroupsWithPostCounts` and `CountChannels` both keep to `platform = 'facebook'`, so the home page does not offer it as a group anyone follows and the dashboard does not count it as a source.
- **"Cancel all" stops every crawl** (added 2026-12-11): `POST /admin/channels/crawl/cancel` → `Service.CancelAll` empties the queue (`CancelAllCrawlRequests`) and cancels the context of every channel being read, so a pass stuck on one channel frees the whole list within seconds instead of running each one to `ChannelTimeout`. `Service.running` holds one `context.CancelFunc` per channel while it is crawled, added and removed by `runWithTimeout` under `runningMu`. A stopped run is recorded with its own status **`cancelled`** (migration `00026_run_cancelled`, `cancelledMessage`), kept apart from `failed` so the crawl log distinguishes a person's decision from a fault. It also ends the **pass** itself (`cancelPass`): stopping only the channels being read would leave the pass waiting out its 2–5 minute gap before the next one while still holding `busy`, so "Đăng nhập" on a bot account would go on being refused with "A crawl is running" for minutes after the button was pressed (fixed 2026-12-11). A pass an editor cancelled is not an error — only the caller's own context (shutdown) is reported. The next scheduled pass starts normally.
- **A killed browser never locks an account out** (added 2026-12-11, after one account failed every crawl at exactly 300s while the other kept working): giving up on a channel cancels its context, which kills Chrome before it can clean up, leaving `SingletonLock`/`SingletonCookie`/`SingletonSocket` in that bot's profile. The next crawl of the **same account** then waits for a browser that is no longer running, times out too and leaves the lock behind again — one stall stops that account for good, while the other accounts are unaffected (their profiles are separate, one per `secretRef`). `clearSingletonLocks` removes them in `Chrome.start` before every launch; only one crawl uses a profile at a time, so a lock found there is always stale. The logged-in session (`Default/Cookies`) is untouched.
- **A timeout says it timed out**: cancelling the context makes the browser fail with "context canceled", so `run` turns any error into `errTimedOut` once its deadline has passed and shows `timedOutMessage`. Without that the admin read every stall as "browser or connection error" and hid which limit was hit.
- **Accounts read side by side, their own channels one after another** (changed 2026-12-10): a pass groups its channels by bot account and gives each account a goroutine, so two accounts crawl at the same time while one account still opens its channels in turn. Between two channels of the **same** account the crawler waits a fresh random `MinChannelGap`–`MaxChannelGap` (**2–5 minutes**), since one reader does not open group after group without pause; a different account does not wait for it. A pass that opens a single channel ("Quét ngay") never waits. An account the platform stops leaves its remaining channels to a later pass, without touching the others. `Result` is added up under a mutex. Tests replace `Service.pause` so they do not sleep.
- On a checkpoint or a logged-out session the account is marked and the crawler **stops**; it never switches accounts or works around the block.

### Media store (`internal/mediastore`)

A media item has two addresses: `src` (the source's own, used first by the pages) and `fallbackSrc` / `fallbackPoster` (our copy, used when the source's address no longer works; left out until the copy exists).

- **Only published posts get a copy** (decided 2026-12-08): drafts and rejected posts never do; a post's media is copied within about 30 seconds of its publication.
- **Channel avatars** (added 2026-12-09): each crawl reads the group's, page's or profile's picture from the page (`avatarScript` in `internal/crawler/browser.go`: the first square image of at least 32px on `fbcdn.net` in the header) and stores its address in `tracked_groups.logo` (`SetChannelLogo`; a new address clears the copy). The media store copies it like a post's media (`logo_stored_key`, `logo_attempts`, `logo_error`; migration `00023_channel_logo_store`), the sweep keeps those files, and `/media/{key}` serves them (a channel is public, so there is no "removed" rule). The APIs answer `logo` (the platform's address) and `fallbackLogo` (our copy), which the frontend's `GroupLogo` uses through `SourceImage`.
- Downloads are plain HTTPS requests **without any account or cookie**, only from the platforms' media hosts (`SourceHosts`, also checked on redirects), image/video content types only, size-limited, 3 tries (`media.store_attempts`, `store_error`).
- Files go to `MEDIA_DIR` (default `data/media`) under a random name (`media.stored_key`). `Store` is the interface an S3/R2 bucket would implement; **only the local folder (`Dir`) exists**.
- `GET /media/{key}` serves a file only while a post that is **not taken down** points at it. `MEDIA_PUBLIC_URL` (default `/api/media`, the frontend's proxy) is the base of the fallback addresses.

### Classifier and analysis

- **Classifier** (`internal/classifier` + `internal/jev`): asks Jev three yes/no questions about a draft's text: drama? breaking news? does it concern Vietnam (about Vietnamese people, in Vietnam or abroad, or something that happened in Vietnam)? A post is `relevant` when it is drama or news (either ≥ 0.7) **and** concerns Vietnam (≥ 0.7); `irrelevant` when it is clearly neither drama nor news (both ≤ 0.3) or clearly does not concern Vietnam (≤ 0.3); else `unknown`. No probability is stored.
- **Analysis** (`internal/analysis` + `internal/hf`): duplicates by word-triple overlap (≥ 0.85 the same, 0.2–0.85 **Jev** decides when `TYPESAFE_API_KEY` is set (a duplicate only when its probability is ≥ 0.7; `analysis.JevReposts`), otherwise the Hugging Face model; a post is compared only with the posts written **within `DedupWindow` (24 hours)** of it (decided 2026-12-08 as "the same Vietnam day", widened 2026-12-10 so a copy posted at 00:20 is still compared with the original of 23:50); and, once analyzed, **by who and where** (decided 2026-12-09): a post of the same day that names someone it names, initials included ("LTN" = "Lưu Thị Nhi", `analysis.SameName`), in the same place ("Sài Gòn" = "TP.HCM", `analysis.SamePlace`), is a look-alike the repost judge confirms or not) → `duplicate_of`, and the duplicate is **removed**: rejected at once by the system and hidden from the admin lists, then deleted like any rejected post 48 hours later (its row stays until then so the crawler does not store the same post again while it is in the feed); then topics (known ids only, at most 3), location and participants (names that occur in the text). A field without information stays empty; a field an editor filled is never overwritten.
- Both send **only the post's text** to the outside service, and only label or fill fields: nothing is published or rejected by them.
- Not built: a Title agent (the title is the post's first line), AI summaries (`ai_summary` exists but stays empty), the press-link checker, crawlers for other platforms, S3/R2 storage.

## Rules that must hold

- **Bot accounts**: store only a label, the account's name or profile link, and `secret_ref` (the *name* of the secret on the crawler host). Never ask for, accept, log or store cookies or passwords.
- **No evasion**: no proxy rotation, no captcha solving, no fingerprint spoofing, no working around a checkpoint.
- **Posts are published exactly as crawled** (decided 2026-12-07): `content` and media are never edited, redacted or blurred; editors cannot change the text (`PUT /admin/posts/:id` has no `content`).
- **Author** (decided 2026-12-08): the poster's **name** is stored (`posts.author`) and returned to editors and in the public post detail. The avatar and the profile address are never read or stored.
- **Participants** are for editors only: never in the public API.
- **Notifications** (`internal/notify`): set up in the admin's settings (`telegramEnabled`, `telegramChatId`, `siteUrl`; the bot token in its own row `telegramBotToken`, written by `PUT /admin/settings/telegram-token`, never returned, only `telegramTokenSet`); the `TELEGRAM_*` / `ADMIN_BASE_URL` env variables stand in for what is not saved. Read at every send, so changes apply without a restart; `POST /admin/settings/telegram-test` sends a test. Never log the token. Messages carry counts, channel/bot names, admin links (`ADMIN_BASE_URL`) and, since 2026-12-09 at the owner's request, **post titles** (the first line, cut to 90 characters) in two places: the relevant posts of a crawl report and the post a takedown request is about; **never more of a post's text, and never a requester's or participant's name**. Events: every crawl (`internal/crawlreport`, the crawler's `Report` hook in `cmd/api`: a failure at once with its reason, except a stopped account, told by the crawler itself; a crawl with new posts once the classifier has labelled them, at most `crawlreport.MaxWait` (10 min) later, as "✅ Crawled “channel”: a/b/c/d" (relevant/irrelevant/unknown/total, no bot name) plus every relevant post, each title a link to the original post on Facebook (`posts.url`) (a failure: "❌ Crawl failed “channel”: reason"); a message longer than `notify.MaxMessage` is split between lines into several; a crawl with nothing new sends nothing), a bot stopped (sent by the crawler in `cmd/api`; the separate `cmd/crawler` sends none), a channel failing 3 times in a row, relevant drafts expiring, a new takedown request (with the post's title), new post suggestions (at most one message an hour). Each event once (`notifications_sent`). **Buttons** (`internal/tgreview`, decided 2026-12-10 by the owner, whose chat has no one else in it): with `TELEGRAM_WEBHOOK_SECRET` set, every relevant new draft also gets its own message with "✅ Publish" / "🚫 Reject"; Telegram posts the press to `POST /telegram/<secret>`, which **only accepts presses from the chat in the settings** (Telegram says which chat, never which editor), applies the ordinary `review.SetState`, and rewrites the message without its buttons. The post's history records it as the **system's** (`editorID` returns nil for an empty `auth.Editor`, as the automatic rejection does). Denying a published post needs a reason, so it stays in the admin. Messages are sent as Telegram HTML (`parse_mode: HTML`): `Once` escapes its text; a message built with `OnceBuilt` escapes its own plain parts.
- **Taking a post down needs a reason** (`review.RemovalReasons`: request, false, privacy, legal, duplicate, other — "other" needs a note): `posts.removal_reason` / `removal_note`, cleared when the post leaves `removed`, recorded in the audit details.
- **Takedown requests** come only from the public form (no manual entry) and store only what the person typed (name, contact, relation, reason), no IP or cookie; deleted 90 days after being handled; an open one is never closed automatically (decided 2026-12-09). Taking the post down is the ordinary state change.
- **Keyword clicks** are keyword + day counts only (`keyword_clicks`), only for keywords in `post_keywords`.
- **Stale drafts** (decided 2026-12-08): a crawled draft (`origin = 'ai'`) that no editor touched for 24 hours (`review.DraftPatience`: no edit, news link or state change since the crawl or the last action) is rejected by the system: `reviewed_by` NULL and an `audit_log` row without an editor (`details.auto`). Manual drafts are never rejected this way.
- **Removed and rejected content**: a taken-down post leaves the public API and its stored media stops being served; a rejected or revoked post is deleted with its media and links 48 hours after the rejection or revocation (`review.RejectedRetention`; revoked posts added 2026-12-09).
- **Post views** (`internal/postview`, decided 2026-12-09): `POST /posts/{id}/view` counts one view of a published post per day in `post_views` (post and day only: no IP, cookie or user id; a visitor's repeat within 30 minutes is skipped in memory). The dashboard's **hot keywords** are the posts' subjects ranked by views, the first name only when a subject names several ("Lê Thị Nhi, Spa K" → "Lê Thị Nhi"); places are not keywords. Purged with the search log's retention.
- **No code in public input** (decided 2026-12-09): the public forms' free text (takedown name/contact/reason, post request url/note/name) is refused with `httpx.MsgCode` when `httpx.HasCode` finds HTML/script markup, a `javascript:`/`data:text/html` address, an inline event handler, a CSS expression, or control / bidirectional-override characters; code typed in the search box is searched for but never logged. Pages still escape everything (React; JSON-LD escapes `<`): this keeps such text out of the database. Add the check to any new public text field.
- **Search log**: keyword and time only. No IP, cookie or user id. A visitor's keyword counts once a minute (`searchlog.RepeatWindow`): the address is kept in memory for that minute only.
- **Abuse protection** (`internal/httpx`: `Gate`, `RateLimit`, `SecureHeaders`; `api.Security`): the API listens on `127.0.0.1` by default (`HOST`); with `INTERNAL_TOKEN` every call but `/health` needs `X-Internal-Token`, and only then is `X-Client-IP` believed (a call naming no visitor is the frontend's own: cached reads, build-time prerendering; not limited). Rate limits per client: public reads, `POST /search-log`, `POST /admin/login` (`RATE_LIMIT_*`); editors' own requests are not limited. Without a token a loopback caller is the frontend speaking for everyone and is not limited per request. Failed logins are throttled per client+email and per email (`auth/limiter.go`), counted before the password check. A password change ends the editor's sessions. Visitor addresses are only used in memory for the limits: never stored or logged.
- **Crawler targets**: the logged-in browser only opens a Facebook group (`/groups/…`), or the timeline of a page or a person (`/<user name>`, `/profile.php?id=<number>`, `/people/<name>/<number>`, `/p/<name-number>`; added at the owner's request on 2026-12-09), never another screen of the site (`crawler.IsSourceURL` / `sourceKind`, with `reservedPaths`); a channel with any other address fails with its own message, and only media addresses on `mediastore.SourceHosts` are stored (`mediastore.IsSourceURL`).
- **Do not add back**: a confidence score (`aiConfidence`, dropped in `00004`), severity or score (`00006`), reaction/comment/share counts (`engagement`).
- **Outside services** get the post's text only: no media, links, group names, or anything about editors.

## Contract with the frontend

- The public JSON types mirror `../dramarada/src/types/post.ts`, the admin ones `src/types/admin.ts`. Change both sides together.
- The frontend's mock (`src/server/mock/query.ts`, `src/lib/text.ts`) is the **reference implementation** of the public API. `internal/api` seeds `testdata/mock` and requires this API to answer exactly like `testdata/golden` (324 list queries, every post detail, meta).
- When a public rule or the mock data changes, change it on both sides, then regenerate the golden files from a frontend running **on its mock** (no `BACKEND_URL`):

  ```bash
  cd ../dramarada && npm run build && USE_MOCK_DATA=1 BACKEND_URL= npx next start -p 3100
  go run ./tools/export-mock -base http://localhost:3100 -out testdata
  ```

- A field that only this API has (e.g. `fallbackSrc`) is `omitempty`, so the golden files stay comparable.
- Defaults shared with the frontend: list `range` defaults to `7d` (`post.DefaultQuery`), page size 10, `group.HomeKeywords = 5`, `review.ExpiringWithin = 4h`, `review.DraftPatience = 24h`.
- `post_keywords` must stay in step with the published posts: `keyword.Refresh` runs in the transaction of every change to a published post (`review.inTx`), after seeding, and at API start.

## Conventions

- **Topics are open** (decided 2026-12-10): `post.Categories` holds the 25 built-in topics, and editors can add more from the review screen or the manual post form (`internal/topic`). `topic.Slug` makes the value by folding the Vietnamese label (`textmatch.Fold`) to lowercase, hyphenated ASCII; a label of at most `MaxLabelRunes` (40) characters. A label already in use — built-in or added — gives its existing topic back rather than a second one (`custom_topics` has a unique index on the folded label). Both review validators take the allowed list (`allowedTopics`: `custom_topics` + `post.Categories`), so a post can only carry topics that exist, and `post.ParseQuery` accepts **any slug-shaped** category (`isTopicValue`, at most 60 characters) so the public search works for a topic added after the build. Topic names stay **Vietnamese**, like the built-in ones.
- **Language**: code comments, docs, logs and test messages in **English**. Messages returned to the UI (`{"error": …}`): **Vietnamese** on the public API (posts, meta, search log, media, the takedown form) and in the shared `httpx` messages (bad request, not found, rate limit, internal error); **English** on the admin API (`/admin/*`: login, review, channels, bots, news sites, settings, takedown handling, crawler buttons, monitor), in the crawler's stop reasons shown to editors, and in the Telegram notifications (decided 2026-12-08: the admin UI is in English; it translates the shared `httpx` messages itself). Admin terms: the `removed` state reads "Revoked", takedown requests "Revoke requests". Removal reasons and topic names stay Vietnamese.
- Every route lives under `/api/v1` (`api.Prefix`), declared relative to it: `r.Handle(http.MethodGet, "/posts/{id}", h)`.
- Responses go through `httpx.JSON` / `httpx.Error` / `httpx.Respond`. Expected failures are `httpx.Problem`s (`Invalid`, `NotFound`, `Conflict`) with a message for the user (Vietnamese or English as above); anything else is logged and answered `500` without internal details.
- Times are RFC 3339 in Vietnam time (`post.InVietnam`); "today" is the calendar day in `Asia/Ho_Chi_Minh`.
- Services take a `now func() time.Time` where time matters, so tests can pin it.
- Empty lists are `[]` in JSON, never `null` (`nonNil`).
- A background loop logs a failed pass and tries the next one; it never crashes the API.

## Tests

- `*_test.go` next to the code. Database tests use `dbtest.New(t)`: a fresh migrated database per test, skipped without `TEST_DATABASE_URL` (so always run through `make test`).
- Outside services are faked: `httptest` servers for Jev, Hugging Face and media sources; a `Browser` fake for Chrome. Tests never reach Facebook or an AI service.
- `internal/api/api_test.go` is the contract test against `testdata/golden`.

## Deployment

`deploy/` holds the production setup for one server (see `deploy/README.md`): `compose.yml` (Caddy for HTTPS → the Next.js app → this API → PostgreSQL; a one-shot `migrate` service runs before the API), `Caddyfile`, `.env.example` and `backup.sh` (nightly `pg_dump`). `Dockerfile` builds the API with `migrate` and `editor`; `.github/workflows/image.yml` pushes it to `ghcr.io/t0dida00/sodaubai_backend` on every push to `main`, and the server only pulls. That image has no Chrome. `Dockerfile.crawler` builds the `:crawler` tag: the same API with Chromium, a virtual screen (Xvfb) and noVNC on port 6080 (`deploy/crawler-entrypoint.sh`), with `CRAWLER_ENABLED` on and `CHROME_NO_SANDBOX=true` (the container is the isolation). `deploy/coolify.yml` (the Coolify setup: database as its own Coolify resource through `DATABASE_URL`) runs the API from it, so a person logs a bot account in on that screen through an SSH tunnel; port 6080 is never published beyond the server's 127.0.0.1.
