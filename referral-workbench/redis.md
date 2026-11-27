# Redis worklist cache

Redis holds a short-lived copy of each clinic's worklist so replicas do not rebuild it from the platform on every request. It is a cache, not a dependency: with Redis down the app still works. The design decision is D5 in [DECISIONS.md](DECISIONS.md).

## What is cached

- Only the platform's referrals, with each patient's name and date of birth (no phone).
- Key: `worklist:{clinicId}:v1`. Value: `{fetchedAt, items}` as JSON.
- Lifetime: 60 seconds by default (`WORKLIST_CACHE_TTL`, bounded to 1 second to 1 hour). An entry is never written without a lifetime, so staleness is always bounded.
- **Review status is never stored in Redis.** It is merged in from Postgres on every request, so a saved review shows on the next request even when the list is a cache hit.
- Clinics never share entries. Users in one clinic share one entry, which is correct because the platform's referral list depends on the clinic, not the user.

## What a response tells the caller

Every worklist response says where its data came from, in an `X-Cache` header and a `cache` object (`status`, `fetchedAt`, `ttlSeconds`). The UI uses this for "loaded 23 s ago".

| Status | Meaning |
| --- | --- |
| `hit` | Served from Redis. |
| `miss` | Not in Redis; fetched from the platform and stored. |
| `refreshed` | `?refresh=true` skipped Redis, fetched from the platform and replaced the entry. |
| `unavailable` | Redis failed; served from the platform without caching. |

`refresh` must be a boolean (`true`, `false`, `1`, `0`, or empty); anything else is 400 `invalid_query`. Search (`?q=`) runs on the stored list, so a search is a hit too.

## Failure behaviour

- **Redis down:** the app serves from the platform and reports `unavailable`. `/readyz`, `/healthz` and the rest of the API (for example saving a review) are unaffected. Readiness deliberately ignores Redis.
- **Read fails, so the write is skipped:** an outage costs one bounded attempt per request, not two.
- **Bounded attempts:** 250 ms to connect, read or write, one connection attempt, no command retries. The client's default of five connection attempts made an unreachable Redis cost about 1.65 s per request; with one attempt it is about 0.25 s, and a test pins that.
- **Partial lists are not cached:** if any patient lookup failed, the list is served but not stored, so the platform's recovery is not hidden for a whole TTL.
- **Unreadable entry:** treated as a miss and replaced.
- **Postgres outage:** the worklist still fails with 503 on a cache hit, because saved reviews are authoritative.
- **Startup:** `REDIS_URL` is required, but nothing connects at startup, so the app starts and serves with Redis down. A malformed URL is reported without quoting it, so a password cannot reach the log.

## Known limits

- No request coalescing: replicas that miss at the same moment each rebuild the list.
- Any signed-in user can force a refresh; this is bounded by the API's concurrency cap.
- Patient names and dates of birth sit unencrypted in Redis for up to one TTL, inside the cluster only.

## How it is tested

- `store.Cache` against miniredis (the real client over the real protocol): expiry, outage, reconnection, the dial-retry bound.
- Service and HTTP layers with an in-memory stand-in that has a movable clock.
- HTTP tests include two app instances sharing one cache, reuse across both replicas, clinic isolation, review freshness on a hit, and an outage leaving readiness at 200.
- Four deliberate breakages were each caught by a test: caching partial lists, writing after a failed read, one key for all clinics, and ignoring refresh.
- **On the real cluster** (`k8s/verify.sh`): one shared key `worklist:riverside:v1` with a TTL of about 60 s; `miss`, `hit` from both replicas, `refreshed`; after `flushall` a `miss`; with Redis scaled to 0 the worklist answers `unavailable`, `/readyz` stays 200 and a review save succeeds; after Redis returns, `miss` then `hit`. Redis runs with `maxmemory 64mb`, `allkeys-lru` and no persistence (`k8s/dependencies/redis.yaml`).

## Trying it locally

```sh
export REDIS_URL=redis://127.0.0.1:6379
docker run -d --name test-redis -p 127.0.0.1:6379:6379 redis:8.2.10-bookworm
curl -si -H "Authorization: Bearer dev-riverside-coordinator" http://127.0.0.1:3100/api/referrals | grep -i x-cache
docker rm -f test-redis
```

First request: `miss`. The next within 60 seconds: `hit`. With `?refresh=true`: `refreshed`. After stopping Redis: `unavailable`.
