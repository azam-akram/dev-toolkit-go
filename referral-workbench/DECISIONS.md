# Design decisions

The design decisions behind the workbench. Each entry gives the choice, how it was built, the alternatives
considered and the reasoning. [README.md](README.md) is the overview.

## D1. Identity: `Authorization: Bearer <credential>` on every API request

**Status:** decided.

**Choice.** The browser sends the selected development credential (for example `dev-riverside-coordinator`) in an
`Authorization: Bearer <credential>` header on every `/api/*` request. A backend middleware calls the platform's
`GET /v1/session` with that credential and puts `clinicId`, `userId` and `role` in the request context.
Handlers, SQL queries and cache keys read scope only from that context.

**Rules.**
- A missing or unknown credential returns `401` on every `/api/*` route.
- The browser never sends clinic or role as input. Request fields cannot override scope.
- `/healthz`, `/readyz` and the static frontend files are exempt, because probes and the initial page load cannot
  carry an identity.
- Changing identity in the UI clears all client state and aborts in-flight requests.

**As built.** `GET /api/session` returns the platform's session plus `canWrite`, true only for a coordinator. The service
uses the same rule (`Caller.CanWrite`) to refuse review and task writes with 403, so the flag the UI is shown and the
check the server makes cannot disagree. The UI uses it to disable controls with a visible explanation; the server
still enforces it on every write.

**Alternatives.**
- Cookie session: sent automatically, adds CSRF concerns and needs server-side clearing when switching identity.
- Query-string token: leaks into logs and browser history.
- Custom header: works, but `Authorization: Bearer` is the standard and matches the platform contract.

**Consequences.**
- One extra platform call per request. Accepted for correctness; no session caching for now.
- The development credential only selects a mock identity; it is not real authentication. Trusted scope comes from the platform's
  session response, and the application applies it to its own Postgres and Redis data.

## D2. Task creation: `Idempotency-Key` header, operation stored before the platform call

**Status:** decided.

**Choice.** Only the task confirm request (`POST /api/referrals/{id}/tasks`) carries an `Idempotency-Key`
header.
1. The browser generates the key once when the user opens the confirm step (for example `crypto.randomUUID()`).
   It satisfies the platform rule: 8-100 ASCII letters, digits, hyphens or underscores.
2. The request sends the key in the header and the edited title and note in the body.
3. The backend writes an operation record to Postgres **before** calling the platform: clinic, user, referral,
   key, title and note, state, task ID. The record is scoped by clinic and user, as the platform scopes keys.
   It then forwards the same key to the platform's `CreateTask`.
4. A `504 outcome_unknown` or timeout sets the state to `uncertain`. The UI offers "retry", which resends the
   same key and same content (the button reads "Check again"). Success is shown only when a receipt with a task ID is returned.
5. The same key with different content returns `409`. If the user edits the draft after an uncertain result,
   that is a new confirmation with a new key.
6. `GET` of a referral's tasks returns pending and uncertain operations with their keys, so the UI can offer
   retry after a page reload.

**As built.**
- `POST /api/referrals/{id}/tasks` takes exactly `{title, note}` and the `Idempotency-Key` header; `GET` on the same path
  lists the attempts for a referral. Only a coordinator can create (403 otherwise, before anything is recorded or sent).
  The title and note are trimmed and checked against the platform's limits first.
- `task_operations` (in the `000001_schema` migration) is keyed by clinic, user and key, like the platform's own keys. It stores the
  title and note and compares them directly, so there is no separate content hash. States are `pending`, `uncertain`,
  `confirmed` and `rejected` (a clear 4xx refusal from the platform; not listed, and the key may be tried again).
  The database requires a task id exactly when the state is `confirmed`.
- Order of events: validate, check the referral belongs to the caller's clinic (the platform answers 404 otherwise),
  record the attempt, call the platform, record the receipt. If the attempt cannot be recorded, the platform is not called.
- A confirmed attempt is answered from Postgres without calling the platform again, so a replay through any replica
  returns the same receipt even while the platform is down. Anything that is not a clear 4xx refusal (a timeout, a 5xx,
  an unreadable answer) is reported as `504 outcome_unknown` and kept as `uncertain`; success is only ever reported with
  the platform's receipt. If the receipt cannot be written to Postgres, the user still gets it, and the next retry
  replays it from the platform and records it.
- The same key with different content is `409 idempotency_conflict`, including an edited retry of an uncertain attempt.
- The listing shows a key only to the user who made the attempt. Anyone who can read the referral sees the outcome.

**Alternatives.**
- Key generated per click with no stored state: cannot recover from a lost response and can create duplicates.
- Server-generated key only: removes the client's ability to retry the same operation after losing the response.
- Browser-only storage of the key: lost on reload and not shared across app replicas.

**Consequences.**
- Retry behaviour holds across replicas because the operation record lives in shared Postgres.
- Needs a `task_operations` table and a migration.
- Reading records or letters never creates an operation; only an explicit confirm does.

## D3. Review storage: one row per clinic and referral, last write wins

**Status:** decided.

**Choice.** Table `reviews(clinic_id, referral_id, status, note, version, updated_by, updated_at)` with primary key
`(clinic_id, referral_id)`.
- `clinic_id` comes only from the platform session (D1), never from the request body. Every query filters on it,
  so a Riverside identity cannot read or write Hillview rows even with a guessed `referral_id`.
- **Conflicting edits: last write wins.** A save is a single upsert on `(clinic_id, referral_id)` that replaces
  `status` and `note` and sets `updated_by` and `updated_at`. The save does not check what the client last read,
  so it never fails because someone else saved first.
- `version` is incremented on each save as an informational counter. It is not checked, so it can be dropped if
  it adds nothing.
- Read-only users can read reviews but writes return `403` in the backend.

**As built.** `PUT /api/referrals/{id}/review` takes exactly `{status, note}`; any other field (clinic, author, version,
referral) is rejected with 400. Status is `in_progress` or `reviewed`; a note is at most 4000 characters (also a database
CHECK). The service checks the caller is a coordinator, then asks the platform for the referral, which answers 404 for
another clinic's referral, so a review can only be written for a referral the caller can see. The save is one
`INSERT ... ON CONFLICT DO UPDATE`, so concurrent saves leave one complete row. The referral detail returns the saved
review and the worklist returns `reviewStatus` (`not_started`, `in_progress` or `reviewed`), both read from Postgres on
every request. If the database is down, reads and writes fail with 503 `reviews_unavailable` rather than showing stale or
empty reviews, which could lead a coordinator to overwrite a note they could not see.

**Why last write wins.**
- A review is an internal coordinator note and a status flag, not a clinical record or a financial value. If two
  coordinators in the same clinic edit the same note at the same moment, the later one is still a valid, current
  statement of where the referral stands.
- It is much simpler: one upsert, no conflict response, no conflict screen. The effort is better spent on the
  parts that are harder to get right (scope, caching, task retries, Kubernetes).
- It is safe across replicas. Postgres serialises the upsert on the primary key, so two app instances cannot
  corrupt the row. The outcome is always one complete saved review, never a mix of two.

**Accepted tradeoff.** If two people save at nearly the same time, the earlier save is overwritten and its author
is not told. This is a deliberate choice, not an oversight.

**Mitigations (cheap).**
- The review panel shows who saved last and when (`updated_by`, `updated_at`), so a coordinator can see that
  someone else has worked on it.
- The UI reloads the saved review when a referral is opened and after a save.

**Alternatives considered.**
- Optimistic concurrency (`version` check, `409` on a stale save): the common choice when lost edits matter.
  Rejected for now because the cost of a lost note is low and it adds backend and UI work. It can be added
  later without a schema change, since `version` already exists.
- Pessimistic locking: needs lock lifetimes and release on browser close, which is more machinery than this
  workflow needs.

**Consequences.**
- Needs a migration creating the table.
- Reviews live only in Postgres, so they survive app and database Pod replacement (with the PVC) and are shared
  across replicas. Redis never holds the authoritative review.
- The policy and its tradeoff are stated in `README.md`.

## D4. Readiness: per-check results, rolled up

**Status:** decided.

**Choice.** The backend evaluates three checks and returns each one with its result and reason:
referral reason present, patient contact phone present, and a supporting letter whose `patientId` **and**
`referralId` both match.
- Each check is `ok`, `missing` (confirmed absent) or `unknown` (the source could not be read).
- Overall status: any `missing` gives **Needs information**; otherwise any `unknown` gives **Unknown**;
  otherwise **Ready**.
- Response shape: `{status, checks: [{name, result, message}]}`, so the UI can explain the outcome in text.
- A failed documents call makes the letter check `unknown`, never `missing` (rf-107). Records are joined only
  by scoped IDs, never by name (rf-102).

**Why.** It explains exactly which item is the problem, keeps unavailable information distinct from confirmed
missing information, and is easy to unit test in Go for rf-101 to rf-110.

**Alternatives.**
- Single status plus one message: simplest, but hides which checks passed and is unclear when two items fail.
- Compute in the browser: duplicates logic, is harder to test, and a second client could disagree.
- Mixed case (one `missing`, one `unknown`): chose Needs information because the coordinator can act on the
  missing item now. The alternative is Unknown until every check can be made.

## D5. Redis worklist cache

**Status:** decided.

**Choice.**
- **What is cached:** only the platform's referral list for a clinic. Review status and permissions are read
  fresh from Postgres and the platform session on every request and merged in, so saved reviews and access
  decisions are never served from Redis.
- **Key:** `worklist:{clinicId}:v1`. The clinic is in the key, so one clinic can never read another's entry.
  `v1` allows a format change later.
- **TTL:** 60 seconds, so staleness is bounded to one minute.
- **Refresh:** a Refresh action sends `?refresh=true`. The backend skips the cache, fetches from the platform and
  overwrites the entry. The UI shows when the list was loaded.
- **Outage or loss:** use a short Redis timeout. If Redis is down, slow or empty, serve from the platform and
  mark the response "cache unavailable". Redis does not affect `/readyz`. Nothing authoritative lives in Redis,
  so loss costs speed only.

**As built.**
- `store.Cache` wraps the Redis client with a 250 ms limit on connecting, reading and writing, one connection attempt
  and no command retries. The client's default of five connection attempts turned an unreachable Redis into about 1.65 s
  per request; with one attempt it is 0.25 s, and a test pins that. `OpenCache` never connects and the app never pings
  Redis at startup, so it starts and serves without it. A cache entry is always written with a lifetime (a write without
  one is refused), so every entry has a bound on its staleness.
- Configuration: `REDIS_URL` is required (the URL only; nothing connects when it is read) and `WORKLIST_CACHE_TTL`
  defaults to 60s and must be between 1s and 1h. A malformed `REDIS_URL` is reported without quoting the URL, so a
  password cannot reach the startup log.
- What is stored under `worklist:{clinicId}:v1` is `{fetchedAt, items}` as JSON: each referral with its patient's name and
  date of birth (no phone). It holds no review status. Review status is merged in from Postgres on every request, and
  search runs on the stored list, so a saved review shows on the next request even when the list is a cache hit.
- Every response carries where its referral data came from, as `cache.status`, `cache.fetchedAt` and
  `cache.ttlSeconds` and as an `X-Cache` header: `hit`, `miss`, `refreshed`, or `unavailable` (Redis failed and the
  platform was used). `?refresh=true` skips the read and replaces the entry; `refresh` must be a boolean, otherwise 400.
- If the read fails the write is skipped, so a broken Redis costs one bounded attempt per request. An unreadable entry is
  treated as a miss and replaced. A list in which any patient lookup failed is served but not stored, so the platform's
  recovery is not hidden for a whole TTL. A Postgres outage still fails the worklist with 503 on a cache hit, because
  saved reviews are authoritative. Readiness ignores Redis.
- Limits to know about: there is no request coalescing, so replicas that miss at the same moment each rebuild the list;
  any signed-in user can force a refresh, which is bounded by the API's concurrency cap; one clinic's users share an entry,
  which is correct because the platform's referral list depends on the clinic and not on the user; the patient names
  and dates of birth sit unencrypted in Redis for up to a TTL, inside the cluster only.
- Tested against miniredis (the real client over the real protocol) for expiry, outage and reconnection, and at the
  service and HTTP layers with a stand-in that has a movable clock. Also verified against the real Redis in the kind
  cluster (`k8s/verify.sh`): one shared key, `miss` then `hit` from both replicas, `refreshed`, a rebuild after a flush,
  and an outage that left the worklist, `/readyz` and review saves working.

**Alternatives.**
- Cache the fully built worklist with review status: faster, but stale review status breaks "saved reviews
  remain authoritative".
- Cache patient and document lookups too: helps the detail view, but adds keys and invalidation that are not
  needed yet.
- TTL of 5 minutes: more reuse, harder to defend as staleness. TTL of 5 seconds: barely any reuse.
- Delete the key on refresh instead of overwriting: the next user then pays the platform cost.
- Fail the request when Redis is down: simple but breaks the app over a cache. Fail `/readyz` when Redis is
  down: would take every replica out of service for a cache problem.

## D6. Migrations and configuration

**Status:** decided.

**Choice.**
- **Migrations:** the app applies pending migrations itself at startup, before it opens its connection pool and starts
  serving (golang-migrate, embedded SQL, pgx v5 driver). golang-migrate takes a Postgres advisory lock, so replicas that
  start together take turns and the later ones find nothing to do. It keeps one row in `schema_migrations` holding the
  current version number and a dirty flag.
  A Kubernetes Job was considered first, to avoid replicas racing, but the library's lock removes that risk and a Job
  adds a manifest, an ordering step and a second command for no other gain.
  Consequences: the app needs to reach the database to start. If it cannot, or a migration fails, the process exits and
  Kubernetes restarts it with backoff; during a rolling update the old, healthy replicas keep serving. The app's
  database user needs permission to change the schema.
- **Configuration:** environment variables. Settings such as `PLATFORM_BASE_URL` and the Redis address come from
  a ConfigMap; the database password and DSN come from a Secret. The platform origin lives only in the ConfigMap,
  so a wrong value is fixed in one place.
- **Probes:** `/healthz` checks only the process. `/readyz` checks Postgres and the platform, not Redis.

**As built.** `k8s/dependencies/` has Postgres (StatefulSet, 1 Gi volume claim, `pg_isready` probes) and Redis (Deployment,
`maxmemory 64mb`, `allkeys-lru`, no persistence). `k8s/application/` has the ConfigMap `workbench-config`
(`PLATFORM_BASE_URL`, `REDIS_URL`, `WORKLIST_CACHE_TTL`, `LOG_LEVEL`), the Service `referral-workbench` and the two-replica
Deployment (`maxUnavailable: 0`, `maxSurge: 1`). The database password is not in the repository: `k8s/deploy.sh` creates the
Secret `workbench-db` once with a random value, and the Pods build the DSN from it. All Pods run as non-root with no
capabilities and a read-only root filesystem, as the namespace's `restricted` Pod Security level requires. A change to the
ConfigMap needs `kubectl rollout restart` because the values are read when a Pod starts. Verified on the real cluster
(`k8s/verify.sh`: cross-replica review, Postgres Pod replacement on the same PVC, Redis loss and outage, the rf-106
replay, and an unreachable-platform-origin fault).

**Alternatives.**
- A Kubernetes Job (or init container) that migrates once before the app starts: keeps schema changes out of the app's
  own database permissions, but adds a manifest and ordering. A reasonable choice for a larger deployment.
- Config file mounted into the pod, or hardcoded values: more code, or would tie the image to one
  environment.

## D7. Server lifecycle: graceful shutdown and structured logs

**Status:** decided.

**Choice.** The HTTP server is created directly in `run()` in `cmd/workbench/main.go`.
- A JSON `slog` logger (`LOG_LEVEL`, default info).
- SIGTERM or Ctrl+C triggers `server.Shutdown` with a 10 second timeout, and `run()` returns only after it completes,
  so in-flight requests (for example a task confirmation) are not cut off.
- Server timeouts: read header 5s, read 15s, write 15s, idle 60s.
- One access log line per request (method, path, status, duration; never the query string or headers). Only `/api/*`
  is concurrency-bounded (`web.Limit`). A handler panic is handled by `net/http`, which keeps the
  process serving, so there is no custom recovery.

**Alternatives.**
- A helper that returns as soon as `Shutdown` begins: the process could then exit with requests still running.
- A separate server runner with a readiness drain delay: avoids requests routed just before a Pod leaves the Service,
  but is more machinery than needed at this scale. Can be added later if needed.
- Run migrations in a separate step: see D6.

## D8. Code layout: handler, service, store

**Status:** decided.

**Choice.** Three layers with one-way dependencies, `handler` to `service` to `store`:
- `internal/handler`: HTTP only. Routes, authentication, JSON, probes and the frontend. It turns a request into a
  service call and a result into a response.
- `internal/service`: business rules: the worklist, the readiness checklist, reviews and task confirmation.
  It knows nothing about HTTP.
- `internal/store`: persistence: Postgres (reviews, task operations, migrations) and the Redis cache.
- `internal/docs`: the embedded OpenAPI contract and Swagger page (D10).
- `internal/config` reads settings, and `cmd/workbench/main.go` only wires the layers together.
- `internal/platformapi` is the HTTP client for the platform, `internal/model` holds the shared records and error type,
  and `internal/web` the HTTP helpers. `internal/mockplatform` (run by `cmd/mockplatform`) stands in for the platform
  in tests and local runs.

Interfaces sit at the layer boundaries and are declared by the layer that uses them (Go's "accept interfaces, return
structs"): the handler declares `handler.Service` for the service methods it calls, and the service declares
`service.Platform`, `service.Store` and `service.Cache`. `Handler` and `Service` themselves
are plain structs, because nothing consumes an interface over them.

The service declares the small `Platform` interface it uses (`Referrals`, `Referral`, `Patient`, `Documents`, `CreateTask`), and the
`platformapi.Client` satisfies it. The caller (`service.Caller`) carries the platform-resolved session and
a client scoped to that user, so every service call is already clinic-scoped.

**Why.** Each kind of change has one obvious home, the business rules are tested without HTTP using a fake platform,
and SQL and Redis code stays out of the HTTP layer. It is a common Go layout.

**Deployment shape: one image serves the API and the UI.** The Go server serves the built React files (`/app/dist`) and
the API on the same port, so the UI and the API run in the same container and Pod, as two identical replicas. The UI is
static files, so this needs no second Deployment, Service or Ingress route, no CORS, and the UI can never be a
different version from the API. At real scale I would serve the static files from a CDN or nginx and keep the Go Pods for
the API only, so the UI could scale and deploy on its own. That is not worth a second image and routing layer here.

**Alternatives.**
- One flat `internal/app` package: simplest at around 600 lines, but would mix HTTP, SQL and cache code once
  Postgres and Redis arrive.
- Interfaces for everything up front: rejected. Interfaces are added only where a test needs a substitute.
- Separate UI and API Pods: rejected for now, for the reasons above.

**Consequences.**
- The service returns `model.Error` values (the project's error type, which carries an HTTP status) so the handler
  can pass them on unchanged. This couples the service to that type, which was accepted to avoid a second error type.
- Tests are split by layer: rules in `service`, HTTP behaviour and the end-to-end cases for rf-101 to rf-112 in `handler`.

## D9. Test-only admin endpoints, migration file names, seed and reset

**Status:** decided.

**Choice.**
- Migrations are pairs, `000001_schema.up.sql` and `000001_schema.down.sql`, the file naming golang-migrate expects.
  `schema_migrations` records the current version number (`1`). The app applies pending ones at startup.
  The whole schema is one migration while nothing is deployed. Once a migration has run anywhere that matters, add a new
  numbered pair instead of editing it. A database migrated under a different set of files must be reset first: drop its tables, including
  `schema_migrations`.
  The `.down.sql` files are kept for manual use; no command or test runs them.
- `store/seed/seed.sql` inserts demo data for the mock platform's sample referrals. It is idempotent: each row is put back
  to its seeded values. `store/seed/reset.sql` truncates the application tables and leaves `schema_migrations` alone,
  so the schema stays recorded as applied. Each new application table must be added to `reset.sql`.
- `POST /admin/seed` (201) and `POST /admin/reset` (204) run them. They exist only when `ENABLE_ADMIN=true`; the
  default is off, and a startup warning is logged when they are on. They need no credential and are not under `/api/`.
- The service and store gain `Seed` and `Reset`; `storetest.SeedReviews` lists the seeded rows, and a database test
  compares the SQL with it so the two cannot drift apart.

**Why.** Seed and reset make demos and tests repeatable: reset to empty, seed a known state, and show the workflow.
Hiding them behind a flag that is off by default keeps a destructive, unauthenticated operation out of the
Kubernetes deployment unless someone turns it on deliberately.

**Alternatives.**
- Require a coordinator credential on the admin endpoints: safer if the flag is ever left on, but a reset that wipes
  everything is not a per-clinic action, so a clinic role is the wrong check.
- A separate admin port, or a CLI command only: avoids exposing HTTP routes, but is harder to call from tests and demos.
- Seed through a Job or the migration: runs once and cannot be repeated on demand.

**Consequences.** `ENABLE_ADMIN` must not be set in the Kubernetes ConfigMap for any shared deployment. It is not set in
the manifests in `k8s/`.

## D10. API conventions

**Status:** decided.

- Every error is JSON `{code, error}`. Client mistakes are 4xx; the platform's 4xx are passed on; anything unexpected is a
  generic 500 that never carries the cause; dependency outages are 503 (`reviews_unavailable`, `tasks_unavailable`) or,
  for an unknown task outcome, 504 `outcome_unknown`.
- Request bodies are strict: only the documented fields, at most 32 KiB, one JSON object. Saving a review replaces the
  whole review, so `status` and `note` must both be sent (the note may be empty); leaving the note out is a 400 instead
  of silently erasing the saved one. Clinic, author, referral and version are never accepted from the client.
- A malformed query string is a 400. A path that names a file but does not exist is a 404, and only extensionless
  client routes fall back to the app shell, so a bad deploy cannot hide behind a 200.
- The wrong method on an existing route is 405 with an `Allow` header; an unknown route is 404. Each path is registered once with the methods it supports, and the `Allow` list is derived from them, so it cannot drift from the routes. Both are checked after
  authentication, so an unauthenticated caller learns nothing about which routes exist.

- The contract is hand-written OpenAPI (`internal/docs/openapi.yaml`), served at `/openapi.yaml` with Swagger UI at
  `/docs`, both without a credential because they hold no data. A test fails if a route or method is added or removed
  without updating it.

## Not done, on purpose

- Drafting a summary of a referral.
- High availability, backups, Redis authentication and a NetworkPolicy: one Postgres and one Redis Pod, as the local
  cluster allows.
- Optimistic concurrency on reviews (D3), request coalescing on the cache (D5), and a session cache for the platform
  call made on every request (D1).
