# dramadar-backend

Backend for Sổ Đầu Bài (Sodaubai) (UI lives in `../dramarada`), written in Go using only the standard library (`net/http.ServeMux` router).

## Running

Requires Go and Docker. Postgres runs in docker compose on host port **55432**.

```bash
make db-up      # start Postgres
make seed       # migrate + load the frontend's mock data (timestamps shifted so "today" has posts), 5 posts to review and sample operations data (bots, workers, runs, searches)
make editor EMAIL=you@example.com NAME="Your name"   # editor account for the admin UI (asks for a password, ≥ 12 chars)
make run        # API on :8080 → curl localhost:8080/api/v1/health
make test       # all tests, including the Postgres-backed contract tests
make lint       # gofmt + go vet
make generate   # regenerate sqlc code after editing SQL
```

To make the frontend read from this API, start it with `BACKEND_URL=http://localhost:8080` (see `../dramarada/CLAUDE.md`). The admin UI is at `/admin` on the frontend and only works in that mode.

Editor accounts are created from the command line only (there is no sign-up): `go run ./cmd/editor create -email E -name N` and `go run ./cmd/editor password -email E` (reset). The password comes from `EDITOR_PASSWORD` or the first line of stdin.

### Facebook crawler (sample)

`cmd/crawler` reads the tracked groups with a real Chrome (it must be installed) and stores new posts as drafts for review.

**From the admin UI** (what `make run` sets up, with `CRAWLER_ENABLED=true`): on *Bot account*, "Đăng nhập" opens the login window on the machine running the API and waits until the person has logged in (`POST /admin/bots/:id/login`, up to 5 minutes); on *Kênh lấy tin*, "Quét ngay" puts that channel in the crawl queue and answers at once with 202 `{ queued: true }` (`POST /admin/channels/:id/crawl`; 409 when the channel has no active bot or crawling is switched off): the scheduled loop is woken and crawls it ahead of the channels that are merely due. The channel list then reports the progress: `crawlState` (`queued`, `running` or null) and `lastCrawl` (`{ status, new, message, finishedAt }` of the latest finished crawl), which the admin polls to show the progress and a toast with the outcome. Only the login keeps its request open (one browser at a time, 409 while busy). Both answer 503 on a server started without `CRAWLER_ENABLED`. Only enable it on a machine with Chrome where a person can see the window.

**On a schedule:** with `CRAWLER_ENABLED=true` the API also crawls by itself (`crawler.Loop`): every minute it looks for the active channels that are due and crawls them. The schedule runs **around the clock**: each day's slots are counted from **midnight Vietnam time**, one every channel crawl interval (set per channel in the admin, **2 hours by default**), so a channel on the default is read twelve times a day — 00:00, 02:00, … 22:00. **Each bot account crawls side by side with the others**, and reads its own channels one after the other, **waiting 2–5 minutes between two of them** (`crawler.MinChannelGap`/`MaxChannelGap`): two accounts are two readers, so they do not queue behind each other. Every run is recorded and the crawler's heartbeat kept. Each crawl reads the **last 3 hours** of the feed (`crawler.Window`), whether or not the channel was crawled before. A channel is skipped while it is paused, has no bot, or its bot is not active; nothing runs while "crawl" or "automation" is off in the settings. A channel asked for with "Quét ngay" (`tracked_groups.crawl_requested_at`) is crawled first on the next pass, whatever its interval, and the request is cleared once it has been crawled. `go run ./cmd/crawler run` is the same loop as a separate process: do not run both on one machine.

**From the command line:**

1. In the admin, add a bot account (its secret name becomes the name of a browser profile, e.g. `fb/bot-1`), activate it, and add a channel with the group's URL and that bot.
2. `make crawler-login BOT="<bot name>"` opens a browser window: log the account in there yourself. The window closes by itself once logged in. The session stays in that profile on this machine (`CRAWLER_PROFILE_DIR`, default `~/.dramadar/crawler-profiles`); no password or cookie goes through the crawler, the API or the database.
3. `make crawl GROUP=<channel id>` crawls that channel now; `make crawl` crawls every due channel once; `go run ./cmd/crawler run` keeps going (one pass a minute, each channel at its own interval). `-headed` shows the window, `-scrolls N` reads further back.

What a pass does (`internal/crawler`): opens the group feed newest first, scrolls a few times at a reading pace, reads the posts from the JSON the page loads (`Extract`), keeps **only the posts the channel's previous crawl did not see** (since that crawl less one hour; 24 hours back for a channel never crawled, which is also the furthest back any crawl reads; older posts in the feed are never stored), and inserts the ones not stored yet (`posts`, state `draft`, id `fb-<post id>`; unique per group and post id, so crawling again never duplicates). The post's text is stored as written; the title is its first line until an editor rewrites it; topics are left empty. Photos and videos (a video only when the feed gives a plain file address, not a segmented stream) are stored as the addresses Facebook served them at, which stop working after a while; once a post is published the media store keeps our own copy of each (see "Media store"). The author's name is read from the post (`posts.author`, the first of the post's "actors"; `''` when the feed does not give it; a post stored without it gets it when crawled again) and returned both to editors and in the public post detail (`author`). The avatar and the profile address are never read. Each pass is recorded in `automation_runs`, and the worker shows in `worker_heartbeats`.

When Facebook asks the account to verify itself (checkpoint) or to log in again, the crawler marks the account `checkpoint` / `error` with a note and stops using it until an editor has dealt with it and activates it again. It is a plain browser: no proxy, no fingerprint changes, no captcha solving, no switching accounts. The crawler does nothing while "crawl" or "automation" is switched off in the settings.

Facebook does not document the feed JSON, so `Extract` is the part to fix when Facebook changes it (`extract_test.go` holds the shape it expects). Automated collection is against Facebook's terms: an account used for it can be restricted at any time.

### Relevance classifier

With `TYPESAFE_API_KEY` set (put it in `.env`, which `make` loads and git ignores), the API labels every draft not judged yet (`internal/classifier`, a pass every 15 seconds, 50 posts at most per pass). For each post it sends the text, and nothing else, to TypeSafe's Jev model (`POST https://api.typesafe.ai/v1/systemone`, [docs](https://docs.typesafe.ai)) with three yes/no questions: is this a controversy/accusation/scam ("drama"), is this a recent newsworthy event ("breaking news"), and does it concern Vietnam (it is about Vietnamese people, in Vietnam or abroad, or about something that happened in Vietnam)? Jev answers each with a probability. A post is relevant when it is drama or news **and** concerns Vietnam:

| Probabilities | `posts.relevance` |
|---|---|
| drama and news both at most 0.3, or Vietnam at most 0.3 | `irrelevant` |
| drama or news at least 0.7, and Vietnam at least 0.7 | `relevant` |
| anything else | `unknown` (left to the editor; not asked again) |

The thresholds (`classifier.Yes`, `classifier.No`) are the starting points Jev's docs suggest. The probabilities are not stored, only the label and when it was given (`relevance_checked_at`). The classifier only labels: it never rejects or publishes. It does nothing while "automation" is off in the settings, and after a failed pass (rejected key, rate limit, model down) it waits 5 minutes; the posts stay unjudged until then. Without a key every post stays `unknown`.

### Analysis agents

With `HF_TOKEN` set, the API analyzes the new drafts in batches: once at start and then every **15 minutes** (`internal/analysis`). The agents ask an open language model through Hugging Face's inference router (`internal/hf`, chat completions answered in JSON) and send it only the posts' text.

1. **Duplicates.** Each draft not checked yet is compared, oldest first, with the posts written **within 24 hours** of it (`analysis.DedupWindow`) that are not duplicates themselves; the same story posted on another day is not treated as a repeat. The comparison counts how much of the shorter text's wording (word triples, ignoring case, punctuation and emoji) is found in the other: 85% or more is the same content; between 20% and 85% a model is asked whether one repeats the other (the 3 closest look-alikes at most; "the same topic" or "a follow-up with new information" is not a repeat): TypeSafe's Jev when `TYPESAFE_API_KEY` is set (one yes/no question about the two texts; a repeat only when the probability is at least 0.7, so a post Jev is unsure about stays for the editors), otherwise the Hugging Face model. A duplicate gets `duplicate_of` = the earlier post and is **removed**: it is rejected at once by the system, never shows in the admin lists or counts, and is deleted for good 48 hours later like any rejected post (its row stays until then, so the crawler does not store the same post again while it is still in the feed). Until it is deleted the kept post reports it (`duplicates`). A duplicate is also deleted with the post it repeats. **By who and where**: once a post has its participants and location (step 4 below), it is compared with the analyzed posts of the same day that name someone it names, initials and honorifics allowed for ("LTN", "L.T.N", "chị Lưu T. N." are all "Lưu Thị Nhi"), and happened in the same place, a city's other names included ("Sài Gòn", "TP.HCM", "Quận 3, TP.HCM"). Such a look-alike is put to the same judge (at most 3); when it says it is the same story, the post is removed the same way. A different incident of the same person in the same city, or a follow-up with new information, is not a repeat.
2. **Topics, location, participants.** For each unique draft, one request with the rules of the three agents; the answer is checked before it is stored:
   - topics: at most 3 ids of the site's topics (`analysis.Topics`, the same list as the frontend) → `categories` and their labels in `tags`;
   - location: a short place name taken from the post → `location`;
   - participants: names of the people, shops and organizations involved → `participants` (shown to editors only). A name that does not occur in the post's text is dropped.

**A field without information stays empty**: the model is told never to guess, and an answer that cannot be read counts as no information. Fields an editor (or a manual post) already filled are kept. Nothing is published or rejected by the agents. A request that fails (bad token, rate limit) stops the pass; the posts left are taken by the next one.

Tests: `make test` covers the extractor and the crawl pass (fake browser); `CRAWLER_BROWSER_TEST=1 go test ./internal/crawler -run TestChromeFetch` also starts Chrome against a local page.

| Env | Used by | Default | Meaning |
|---|---|---|---|
| `DATABASE_URL` | api, migrate, seed, editor, crawler | — (required) | PostgreSQL connection string |
| `CRAWLER_ENABLED` | api | `false` | Run the crawler inside the API: scheduled crawls, and the admin's "Quét ngay" and "Đăng nhập" buttons |
| `CRAWLER_PROFILE_DIR` | api, crawler | `~/.dramadar/crawler-profiles` | Directory of the accounts' browser profiles (the logged-in sessions); keep it private |
| `CHROME_PATH` | api, crawler | the installed Chrome | Chrome binary to run |
| `TYPESAFE_API_KEY` | api | — | Key of TypeSafe's Jev model: when set, new drafts are labelled drama/breaking news or not (see "Relevance classifier"). `make` reads it from a git-ignored `.env` |
| `JEV_MODEL` | api | `jev-latest` | Jev model the classifier asks |
| `HF_TOKEN` | api | — | Hugging Face token: when set, the analysis agents run on new drafts (see "Analysis agents"). Also read from `.env` |
| `HF_MODEL` | api | `meta-llama/Llama-3.3-70B-Instruct` | Model the analysis agents ask, by its Hugging Face id |
| `TELEGRAM_BOT_TOKEN` | api | — | Telegram bot token (from @BotFather) for the editors' notifications; secret, keep it in `.env` |
| `TELEGRAM_WEBHOOK_SECRET` | api | — | 16+ characters; turns on the Publish / Reject buttons under a draft's Telegram message and mounts `POST /telegram/<secret>` for them. Secret: it is the only thing guarding that route |
| `TELEGRAM_CHAT_ID` | api | — | Chat (or group) the notifications go to; both settings are needed |
| `ADMIN_BASE_URL` | api | — | Public address of the frontend, for links in notifications |
| `MEDIA_DIR` | api | `data/media` | Folder our copies of crawled images and videos are kept in; `off` keeps none |
| `MEDIA_PUBLIC_URL` | api | `/api/media` | Base address browsers reach those copies at (the frontend's proxy; a bucket's public address with S3/R2) |
| `HOST` | api | `127.0.0.1` | Address the API listens on: only this machine by default. Set `0.0.0.0` in a container or when the frontend runs elsewhere, and then set `INTERNAL_TOKEN` |
| `PORT` | api | `8080` | TCP port (1–65535) |
| `INTERNAL_TOKEN` | api | — | Secret (≥ 32 characters) the frontend's server must send as `X-Internal-Token` on every call but `/health` (403 otherwise). Only with it is the frontend's `X-Client-IP` header (the visitor's address) believed; a call without it is the frontend's own (cached reads, prerendering at build time) and is not rate limited |
| `RATE_LIMIT_PUBLIC` | api | `300` | Public reads (posts, meta, media) a minute per client; `0` turns it off |
| `RATE_LIMIT_SEARCH_LOG` | api | `10` | `POST /search-log` a minute per client; `0` turns it off |
| `RATE_LIMIT_LOGIN` | api | `10` | `POST /admin/login` a minute per client; `0` turns it off |
| `SHUTDOWN_TIMEOUT` | api | `10s` | How long graceful shutdown waits for in-flight requests |
| `TEST_DATABASE_URL` | tests | — | Server where tests may create throwaway databases; DB tests are skipped without it |

Invalid values make the process exit at startup with an error.

## Project structure

Packages are organized **by feature**; shared HTTP plumbing, the database and process concerns live in their own packages. The full roadmap (crawler → AI analysis → editor review) is in the plan: phase 1 serves the public API from Postgres, phase 3 (review) adds the editors' admin API.

```
cmd/
├─ api/                # HTTP API: wires config → db → services → server; no logic
├─ migrate/            # applies pending migrations (run before deploying a new API version)
├─ editor/             # creates editor accounts / resets their password
├─ crawler/            # Facebook crawler (sample): `login` an account in a browser window, `run` crawl passes
└─ seed/               # dev only: loads testdata/mock/data.json (+ drafts.json, posts awaiting review; operations.json, admin dashboard samples)
internal/
├─ config/             # env vars → Config (validated)
├─ server/             # http.Server lifecycle: timeouts, graceful shutdown on SIGINT/SIGTERM
├─ api/                # root handler: mounts every feature under /api/v1; contract tests
├─ httpx/              # domain-agnostic HTTP helpers: Router, JSON/Error, Logging/Recover middleware
├─ db/                 # pgx pool, embedded goose migrations (migrations/), SQL (queries/) → sqlc code (sqlc/)
│  └─ dbtest/          # a fresh migrated database per test
├─ textmatch/          # Vietnamese keyword matching (port of the frontend's src/lib/text.ts)
├─ health/             # GET /api/v1/health
├─ post/               # public posts: model, search service, Postgres store, handlers
├─ group/              # tracked groups: GET /api/v1/meta
├─ auth/               # editors, password login, sessions (Bearer token), login rate limit, Require middleware
├─ review/             # admin: posts by state, manual drafts, edit, workflow transitions, news links, audit log
├─ dashboard/          # admin: GET /admin/dashboard (metrics, review queue, hot topics/tags/searches)
├─ channel/            # admin: tracked groups ("kênh nguồn", where originals are crawled) list/add/edit/pause
├─ newssource/         # admin: news sites ("kênh báo chí", searched by the AI for reputable articles) list/add/edit/pause
├─ bot/                # admin: crawler accounts (label + secret name only, never credentials)
├─ automation/         # admin: worker heartbeats + pipeline runs; Recorder for the workers
├─ analysis/           # analysis agents (Hugging Face): duplicates, topics, location, participants of new drafts
├─ classifier/         # relevance classifier: asks Jev whether a draft is drama or breaking news → posts.relevance
├─ crawler/            # the crawl worker: Chrome session per account, feed JSON → posts, drafts + runs + heartbeat
├─ setting/            # admin: runtime settings (key/value jsonb, merged with defaults)
├─ searchlog/          # anonymous search keywords: POST /search-log, top keywords, retention purge
└─ seed/               # loads mock data (cmd/seed and tests)
testdata/              # mock data + golden responses captured from the frontend (tools/export-mock)
tools/export-mock/     # regenerates testdata from a running frontend
```

Dependencies point one way: `cmd → api → features → httpx/db`. A feature may use another's types only without creating a cycle (`group` uses `post.InVietnam`).

### Adding a feature

1. Create `internal/<feature>/`. Split it into files as it grows, not sub-packages:
   - `model.go` — JSON types matching `../dramarada/src/types/post.ts` (camelCase tags)
   - `store.go` — store interface implementation over `internal/db/sqlc`
   - `service.go` — business rules, depending on a `Store` interface (unit-testable with a fake)
   - `handler.go` — `Register(r *httpx.Router, …)`: parse the request, call the service, write the response
   - `*_test.go` next to each file
2. Put SQL in `internal/db/queries/<feature>.sql`, schema changes in a new `internal/db/migrations/NNNNN_<name>.sql`, then `make generate`.
3. Call its `Register` in `internal/api/api.go` and build it in `cmd/api`.

Routes are declared relative to the prefix: `r.Handle(http.MethodGet, "/posts/{id}", h)` serves `GET /api/v1/posts/{id}` (and `HEAD`).

### HTTP conventions

- Every route lives under `/api/v1` (`api.Prefix`); a breaking change gets a new prefix (`/api/v2`) instead of changing v1.
- Responses go through `httpx.JSON` / `httpx.Error`. Unknown route → `404 {"error"}`; wrong method → `405 {"error"}` with `Allow`; handler error or panic → logged + `500 {"error"}` without internal details.
- Times are RFC 3339 in Vietnam time (`+07:00`).
- `GET /api/v1/health` → `200 {"status":"ok"}`, not request-logged.

### Media store

`internal/mediastore` keeps our own copy of every crawled image and video, so a post still shows them when the source's address has expired. A media item therefore has two addresses in the API: `src` (the source, used first by the pages) and `fallbackSrc` / `fallbackPoster` (our copy, left out until it exists).

- Only **published** posts get a copy: drafts and rejected posts never do, and a post's media is copied within about 30 seconds of its publication.
- Every 30 seconds the API downloads the media of published posts not copied yet (20 per pass, 3 tries each; the reason of a failure is in `media.store_error`). Downloads are plain HTTPS requests without any account or cookie, only from the platforms' media hosts (`mediastore.SourceHosts`, also checked on redirects), with a size limit (25 MB images, 300 MB videos) and only image/video content types.
- Files go to `MEDIA_DIR` (default `data/media`, git-ignored; `off` disables the store) under a random name (`media.stored_key`). `mediastore.Store` is the interface an S3/R2 bucket would implement; only the local folder (`Dir`) exists.
- `GET /api/v1/media/{key}` serves a file (ranges supported) while a post that is not taken down points at it: taking a post down takes its stored media offline, and a draft's file is only reachable by its random name. The frontend proxies it at `/api/media/{key}`, which is the default of `MEDIA_PUBLIC_URL` (the base of `fallbackSrc`; set it to a bucket's public address with an S3/R2 store).
- Every hour the files no row points at any more (posts deleted, e.g. 48 hours after rejection) are deleted.

### Keeping the frontend contract

`testdata/golden/` holds the frontend mock API's responses for 324 list queries, every post detail and meta. `internal/api` seeds the same data and requires identical JSON (times compared as instants). When the frontend's rules or mock data change, regenerate:

```bash
cd ../dramarada && npm run build && USE_MOCK_DATA=1 BACKEND_URL= npx next start -p 3100   # in another terminal
go run ./tools/export-mock -base http://localhost:3100 -out testdata
```

## API contract used by the UI

Source of truth for the data types: `../dramarada/src/types/post.ts`. The backend must keep these types unchanged so the UI needs no edits. The browser never calls this API directly: it keeps calling the frontend's own `/api/*` routes, whose server code (`src/server/posts.ts`) calls this API when `BACKEND_URL` is set. Only published posts are served.

| Endpoint | Parameters | Response |
|---|---|---|
| `GET /api/v1/posts` | `q`, `category` (`all` or a value of `src/lib/categories.ts` / `post.Categories`), `range` (`today \| 7d \| 30d \| all`, default `7d`), `sort` (`newest \| oldest`), `page` (≥1) | `PostsResponse` `{ items, total, matched, page, pageSize }` |
| `GET /api/v1/posts/:id` | — | `PostDetail`, or 404 `{ error }` |
| `GET /api/v1/posts/:id/related` | — | `Post[]` (up to 4), or 404 `{ error }` |
| `POST /api/v1/posts/:id/view` | — | 204: one view of a published post, counted for its day (post and day only; a repeat by the same visitor within 30 minutes is not counted; anything else is ignored). The admin dashboard ranks the posts' subjects by these views (`hotKeywords`) |
| `GET /api/v1/posts/ids` | — | `string[]`: every published post id (prerendering, sitemap) |
| `GET /api/v1/meta` | — | `MetaResponse` `{ lastUpdated, groupsFollowed, groups }`; a group carries `logo` (its avatar at the platform, read by the crawler) and `fallbackLogo` (our stored copy, used when that address stops working) |

### Takedowns, keywords and notifications

- `POST /api/v1/takedown-requests { postId, name, contact, relation (named|representative|other), reason }` → 201 `{id}`; 404 unless the post is published; 422 on invalid fields; rate limited (3 a minute per client). Admin: `GET /api/v1/admin/takedown-requests?status=open|done|dismissed|all` → `{ items, counts }`; `POST /api/v1/admin/takedown-requests/{id} { status, note }` (recorded in the post's audit log as `takedown`). Handled requests are deleted after 90 days.
- `POST /api/v1/post-requests { url, note, name, email }` (a post suggested from the public site; only `url` is required, http/https; `email` must be a bare address when given) → 201 `{id}`; 422 on invalid fields; rate limited like takedown requests. Spam protection: at most 10 suggestions per visitor in 24 hours (429), at most 500 open suggestions in all (429), a link already waiting is not stored twice (its id is answered), a form whose hidden `website` field is filled is a bot's (answered 201 `{id: 0}`, nothing stored), and the editors' Telegram is told at most once an hour. Admin: `GET /api/v1/admin/post-requests?status=open|done|dismissed|all&page=` → `{ items, total, page, pageSize (20), counts }`; `POST /api/v1/admin/post-requests/status { ids (1–100), status }` → `{ changed }`. No IP or cookie is stored; a suggestion left open for 24 hours is dismissed by the system (`expiresAt` on open ones), and handled suggestions are deleted after 90 days.
- `POST /api/v1/keyword-clicks { keyword }` → 204: one more click today for a keyword of `post_keywords` (ignored otherwise). `post_keywords` holds the first kind of each published post's subject ("Shop, Spa" → "Shop"; the home page's "Đang hot"; rebuilt in the transaction of every change to a published post) and feeds `/meta`'s `keywords`.
- `GET /api/v1/admin/posts` also takes `title` (words of the title, matched without diacritics); draft items carry `expiresAt`, and the draft list `expiringDrafts` (by label, within 4h). The dashboard has `expiringDrafts` too.
- **Publishing from Telegram** (`internal/tgreview`): set `TELEGRAM_WEBHOOK_SECRET` (16+ characters) and `ADMIN_BASE_URL`. The API then registers the webhook itself on every start (`setWebhook`, pointed at `<ADMIN_BASE_URL>/api/telegram/<secret>`), so a new token, secret or domain takes effect by itself; nothing is registered by hand. The address is the **frontend's** proxy route (`src/app/api/telegram/[secret]`), which passes the press on to this API: only the frontend is reachable from the internet, so a webhook pointed straight at the API would never be delivered. Every relevant new draft then arrives with "Publish" and "Reject" buttons. Only presses from the chat in the settings are accepted (Telegram says which chat a press came from, not which editor), so the group must hold the editors only; the post's history records the change as the system's. Without the variable there is no webhook route and no buttons.
- Telegram notifications (`internal/notify`, `internal/alerts`) are set up in the admin's settings (chat id, site address, switch; the bot token via `PUT /api/v1/admin/settings/telegram-token`, never returned; `POST /api/v1/admin/settings/telegram-test` sends a test), with the `TELEGRAM_*` variables as a fallback: every crawl (a failure at once; new posts once the classifier has labelled them, at most 10 minutes later: "✅ Crawled “channel”: 5/2/3/10" (relevant/irrelevant/unknown/total) and every relevant post, each title a link to the original post (split into several messages when long); nothing when nothing was new), a stopped bot, a channel failing 3 crawls in a row, relevant drafts expiring within 4 hours (at most every 2 hours), a new takedown request (with the post's title), new post suggestions (at most one message an hour). Each event is sent once (`notifications_sent`); messages carry post titles only in those two places, never more of a post's text and never anyone's name.

### Admin API

Used by the frontend's admin area (`../dramarada/src/features/admin`, server-side only). Every route except login needs `Authorization: Bearer <token>`; a missing or expired session gets 401.

| Endpoint | Body | Response |
|---|---|---|
| `POST /api/v1/admin/login` | `{ email, password }` | `{ token, expiresAt, editor }` (session lasts 7 days); 401 wrong credentials; 429 after 5 failures in 15 minutes from one client for one email, or 50 in an hour for one email from all clients (a failure elsewhere never locks the editor out of their own address) |
| `POST /api/v1/admin/logout` | — | 204 |
| `GET /api/v1/admin/me` | — | `{ id, email, name }` |
| `GET /api/v1/admin/posts` | query `state` (`draft \| published \| rejected \| removed`, default `draft`), `page`, and the optional filters `relevance` (`relevant \| irrelevant \| unknown`), `group` (channel id), `origin` (`ai \| manual`); `counts` follow the filters; 400 for an unknown value | `{ items, total, page, pageSize (20), counts }` (posts that repeat another post are left out; each item carries `participants`, `duplicates` (how many posts repeat it), `url`, the original post's address, `origin`, and `relevance`: `relevant \| irrelevant \| unknown`, whether the post is drama or breaking news, as judged by the relevance classifier); drafts most recently crawled first (within one crawl, newest post first), other states most recently updated first |
| `GET /api/v1/admin/posts/:id` | — | the post with its `content` (the text as crawled, also what is public), every media item, `allowedStates`, `history` (newest first) |
| `PUT /api/v1/admin/posts/:id` | `{ subject, location, summary, tags, categories, status }` (the text is not editable; a `subject` needs a `name`, and an empty `kind` is filled with the first of the names: "MASTER ANH ĐỨC, Nguyễn Anh Đức" → "MASTER ANH ĐỨC") | the post; 422 with a message when a field is invalid |
| `POST /api/v1/admin/posts/:id/state` | `{ state, reason?, note? }` (reason required for `removed`: request, false, privacy, legal, duplicate, other; other needs a note) | the post (with `removal` while taken down); 422 without a valid reason; 409 if the workflow does not allow it (draft → published/rejected, rejected → draft, published → removed, removed → published) |
| `PUT /api/v1/admin/posts/:id/links` | `[{ title, publisher, url, publishedAt }]` (replaces all) | the post; 422 with a message when a link is invalid |
| `POST /api/v1/admin/posts` | `{ groupId, url, postedAt, content, summary, location, categories, tags }` (the admin sends one tag per category: its label) | a manual draft (`origin: "manual"`), reviewed like any other; 422 with a message |
| `GET /api/v1/admin/monitor/crawls` | query `status` (`running \| succeeded \| failed \| interrupted`), `group` (channel id), `from` / `to` (days `YYYY-MM-DD` in Vietnam time, both included; either may be left out), `page`, `pageSize` (1–100, default 30) | `{ items, total, page, pageSize, channels }`: crawls newest first (`startedAt`, `finishedAt`, `durationSeconds`, `channel`, `bot`, `found` = today's posts read, `new` = stored as drafts, `message`); a run still running 10 minutes after it started reads `interrupted`. `channels`: every Facebook channel with its account, last successful crawl and last attempt |
| `GET /api/v1/admin/monitor/activity` | query `category` (`posts \| takedowns \| settings`), `status` (what the action did, one of the category's: `created \| edited \| published \| rejected \| removed \| draft`; `done \| dismissed \| open`; `settings \| channel \| bot \| news_source`), `from` / `to` (days `YYYY-MM-DD` in Vietnam time, both included; either may be left out), `page`, `pageSize` (1–100, default 30) | `{ items, total, page, pageSize, counts }`: the audit log newest first (`at`, `editor` ("" = the system), `action`, `details`, `post` `{ id, title, state }` or null, `target` = the channel, account or news site of a settings action, `kind` = what it did) |
| `GET /api/v1/admin/monitor/crawls/export`, `GET /api/v1/admin/monitor/activity/export` | the same filters as the logs, without `page` / `pageSize` | a CSV file (`text/csv`, UTF-8 with a byte order mark, offered as a download): every matching entry newest first, 10,000 at most (`monitor.ExportLimit`); columns named for people (`monitor.CrawlColumns` / `monitor.ActivityColumns`), times in Vietnam time, the system as `System`. Cells a spreadsheet would run as a formula (`=`, `+`, `-`, `@`…) get a leading `'` (`csvx.Safe`) |
| `GET /api/v1/admin/dashboard` | — | `{ periodDays, posts (by state + total), publishedInPeriod, channels {active,total}, bots (by status), workers {online,total}, automationEnabled, reviewQueue, hotTopics, hotTags, hotKeywords, trend }` (period: 7 days; `hotKeywords` = `{ keyword, views }`, the subjects of the posts viewed the most; `trend` = 14 days of `{ date, newPosts, published, searches, views }` in Vietnam time, today last) |
| `GET /api/v1/admin/channels` | — | every tracked group with `crawlIntervalMinutes`, `active`, post counts and `bot` (`{ id, label, status }` of the crawler account that reads it, or null) |
| `POST /api/v1/admin/channels` | `{ name, url (optional), externalId, members, crawlIntervalMinutes (15–1440), active, botId (a crawler account or null) }` | `{ id }` (slug of the name); 409 name taken; 422 unknown bot |
| `POST /api/v1/admin/channels/crawl` | — | 202 `{queued: N}`: queues every tracked channel whose account is active ("Crawl all"); they are crawled one after another by the next pass. 409 while crawling is switched off, 422 when no channel has an active account |
| `PUT /api/v1/admin/channels/:id` | same as POST | `{ id }`; a paused channel disappears from `/meta` |
| `POST /api/v1/admin/channels/import` | `{ rows: [{ line, name, url, externalId, members, crawlIntervalMinutes (0 = 60), bot (a crawler account's name, case ignored, "" = none) }] }` (1–500 rows, read from a CSV by the admin) | `{ created, errors: [{ line, message }] }`: **all or nothing**, every row checked first (the POST rules, a name used once in the file and not taken, a known bot); with any error nothing is created (still 200). New channels start active; each is audited (`channel.create`, `via: "import"`) |
| `GET /api/v1/admin/news-sources` | — | every news site `{ id, name, domain, active, createdAt, links }`, active first; `links` = verified links on that domain or a subdomain |
| `POST /api/v1/admin/news-sources` | `{ name, domain, active }` | `{ id }`; `domain` may be a full address (reduced to the host without `www.`); 409 name or domain taken; 422 invalid domain |
| `POST /api/v1/admin/news-sources/import` | `{ rows: [{ line, name, domain, active }] }` (1–500 rows) | `{ created, errors: [{ line, message }] }`: all or nothing as for channels (a name and a domain used once in the file and not taken); audited `news_source.create` with `via: "import"` |
| `PUT /api/v1/admin/news-sources/:id` | same as POST | `{ id }`; 404 unknown id |
| `GET /api/v1/admin/bots` | — | crawler accounts, problems first |
| `POST /api/v1/admin/bots` | `{ label, account, secretRef }` | the account, created `paused` |
| `PUT /api/v1/admin/bots/:id` | `{ label (bot name), account (optional name or profile link, never a credential), secretRef, status (active \| paused) }` | the account; `checkpoint`/`error` are set by the crawler only |
| `GET /api/v1/admin/bots/export` | — | the accounts as a CSV file, columns named like the admin's table (`Account, Bot name, Status, Status message, Secret, Last used, Last updated`; names only, never a credential) |
| `POST /api/v1/admin/bots/import` | `{ rows: [{ line, label, account, secretRef }] }` (the admin reads the CSV; 200 at most) | `{ created, errors: [{ line, message }] }`, all or nothing: every line is checked with the rules of an account added by hand (a name used once in the file and not taken, no cookie or password) and nothing is created while any line is wrong; imported accounts start `paused` |
| `GET /api/v1/admin/automation` | — | `{ enabled, crawlEnabled, model, workers (online = heartbeat < 2 min), last24h (stats per kind), runs (30 latest) }` |
| `GET/PUT /api/v1/admin/settings` | `{ automationEnabled, crawlEnabled, hfModel, defaultCrawlIntervalMinutes, searchLogRetentionDays }` | the settings + `updatedAt`; 422 with a message |

Public, not authenticated: `POST /api/v1/search-log {q}` → 204 records one anonymous search keyword (normalized, 2–100 characters; no IP, cookie or user id). A visitor searching the same keyword again within a minute is counted once (`searchlog.RepeatWindow`; the check keeps their address in memory for that minute only, never in the database), so one visitor cannot push a keyword up the "most searched" list. The API deletes keywords older than `searchLogRetentionDays` (default 90) every 6 hours.

Every change (posts, channels, bots, settings) is written to `audit_log` in the same transaction. The public API serves every media item of a published post, as crawled: nothing is blurred or held back.

For detailed rules (Vietnamese text matching, "today" in UTC+7, `PAGE_SIZE = 10` pagination, clamping out-of-range pages…) see the "Mock API" section of `../dramarada/CLAUDE.md`. The reference implementation is `../dramarada/src/server/mock/query.ts`; invalid query values fall back to defaults instead of failing.

Errors are returned as `{ "error": "<Vietnamese message>" }` with the HTTP status; the UI's `lib/api.ts` reads `body.error`. Error messages are shown to end users, so they stay in Vietnamese; code comments, logs and docs are in English.

## Privacy

A crawled draft that no editor handled within 24 hours (`review.DraftPatience`: no edit, news link or state change since it was crawled or last acted on) is rejected by the system itself (`review.RejectStaleLoop`, every 10 minutes); its history gets a state change without an editor (`editor: ""`, `details.auto: true`). Drafts typed in by an editor are not affected.

Rejected and revoked posts are deleted for good 48 hours after they were rejected or revoked (`review.RejectedRetention`), with their media and news links: the API runs `review.PurgeRejectedLoop` on start and then every hour. Until then they stay in the admin's "Đã từ chối" tab and can still be moved back to draft.

Posts are published exactly as crawled (decided on 2026-12-07): a crawled post is a single `posts` row (there is no separate raw table since migration `00009_merge_raw_posts`), and the public API returns its `content` and all its media as crawled, without redaction or blurring. Reaction, comment and share counts are not stored or returned (no `engagement`); do not add them back, and editors cannot edit the text (`PUT /admin/posts/:id` has no `content`). The poster's name is stored (`posts.author`) and returned to editors and in the public post detail; the avatar and profile address are never read. People named in a post can ask for it to be taken down (state `removed`).

Bot accounts store only a label and `secret_ref`, the name of the secret on the crawler host that holds the session; cookies and passwords are never sent to or stored by the API (the field rejects anything that looks like one). When Facebook shows a checkpoint the crawler marks the account `checkpoint` and stops: it never switches accounts or tries to get around the block.
