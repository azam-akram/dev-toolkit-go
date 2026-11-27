# Referral Workbench

A web application that helps clinic coordinators work through incoming referrals: find one, check that the intake
information is complete, save a review and create a follow-up task. It is built with a Go backend and a React
frontend, uses Postgres and Redis, and runs on Kubernetes.

Patient records, supporting letters, identities and tasks belong to an external system, called the platform here. A mock
platform with made-up data is included, so the whole application runs locally.

- [What it does](#what-it-does)
- [Quick start](#quick-start)
- [Run in the local cluster](#run-in-the-local-cluster)
- [Run without the cluster](#run-without-the-cluster)
- [Tests](#tests)
- [Use it](#use-it)
- [Configuration](#configuration)
- [Troubleshooting](#troubleshooting)
- [Stop and clean up](#stop-and-clean-up)

## What it does

- **Worklist and search** of a clinic's referrals, with the review status of each.
- **Readiness checklist** per referral: a referral reason, a patient contact phone number and a supporting letter for
  that patient and referral. The result is **Ready**, **Needs information** or **Unknown**: information that could not
  be checked is never reported as missing.
- **Reviews** (note and status), stored in Postgres and shared by every replica.
- **Follow-up tasks**, created only after an explicit confirmation. If the platform's answer is lost, retrying cannot
  create a duplicate, and success is only reported with the platform's receipt.
- **Clinic scope and roles:** users see only their own clinic, and read-only users cannot write, in the UI or the API.
- **Caching:** the worklist is cached in Redis for a bounded time, can be refreshed, and still works if Redis is down.

## Built with

| Part | Choice |
| --- | --- |
| Backend | Go, standard library `net/http`, in handler, service and store layers |
| Frontend | React, TypeScript, Vite |
| Data | Postgres (pgx, golang-migrate), Redis (go-redis) |
| API docs | OpenAPI, served with Swagger UI at `/docs` |
| Deployment | Docker, Kubernetes (kind for local runs), two stateless replicas |

## Layout

| Path | Contents |
| --- | --- |
| `cmd/workbench` | the application |
| `cmd/mockplatform`, `internal/mockplatform` | the mock platform |
| `internal/handler`, `internal/service`, `internal/store` | HTTP, business rules, persistence |
| `internal/platformapi` | client for the platform |
| `src`, `tests` | React app and its tests |
| `k8s`, `scripts` | manifests and cluster scripts |

## Quick start

This runs everything in a local Kubernetes (kind) cluster. Run the commands from this folder, in a Linux, macOS or WSL2
shell.

You need:

- Docker, running (on WSL2, with Docker Desktop's WSL integration enabled)
- `kubectl`
- Node.js 24 and pnpm 11.25.0

Go is not needed here, because the image is built inside Docker. `kind` does not have to be installed: the cluster
script uses the one on your `PATH`, or downloads a pinned release into `.local/bin`.

```sh
pnpm install --frozen-lockfile
pnpm cluster:up        # 1. kind cluster, application image and mock platform
bash k8s/deploy.sh     # 2. Postgres, Redis and the application
pnpm app:forward       # 3. http://127.0.0.1:3120 (leave this running)
```

Then open <http://127.0.0.1:3120> and see [Use it](#use-it). The first run takes a few minutes while images are
downloaded.

## Run in the local cluster

Order matters: `pnpm cluster:up` creates the cluster and the mock platform, then `k8s/deploy.sh` adds the dependencies
and the application.

`k8s/deploy.sh` is safe to run again:

1. Creates the Secret `workbench-db` with a random database password if it is missing. No secret is in the repository.
2. Applies `k8s/dependencies/` (Postgres StatefulSet with a PVC, Redis with `maxmemory` and no persistence) and waits.
3. Applies `k8s/application/` (ConfigMap, Service `referral-workbench` on port 80, Deployment with two replicas).

There is no migration Job. Each replica applies the SQL migrations at startup under a database lock, so the replicas take
turns. If Postgres is not reachable yet, a replica exits and Kubernetes restarts it until it is.

Use the private kubeconfig for `kubectl` (the default context is untouched):

```sh
alias k='kubectl --kubeconfig .local/kubeconfig --context kind-referral-workbench -n referral-workbench'
k get deploy,statefulsets,pods,svc,pvc
k logs deploy/referral-workbench --tail=20
```

After changing code, build the new image and roll it out:

```sh
pnpm image:load
bash k8s/deploy.sh
```

### Verify the deployment

```sh
bash k8s/verify.sh
```

It talks to each replica directly and prints what it sees: a review saved through one replica is read through the other
and survives deleting `postgres-0`; the worklist cache goes miss, hit, refreshed, and rebuilds after `flushall`; with
Redis scaled to 0 the worklist is still served and `/readyz` stays 200; rf-106 is retried through the other replica and
one task exists; cross-clinic, viewer and unauthenticated calls return 404, 403 and 401. It changes data (a review and a
task) and deletes the Postgres and Redis Pods.

## Run without the cluster

You need Go 1.27, Node.js 24, pnpm and Docker (for Postgres and Redis).

Start the dependencies:

```sh
docker run -d --name test-postgres -e POSTGRES_PASSWORD=test -e POSTGRES_DB=workbench_test \
  -p 127.0.0.1:55432:5432 postgres:17.11-bookworm
docker run -d --name test-redis -p 127.0.0.1:6379:6379 redis:8.2.10-bookworm
```

In a second terminal, start the mock platform (port 4010):

```sh
go run ./cmd/mockplatform
```

In the first terminal, build the UI and start the application:

```sh
pnpm install --frozen-lockfile
pnpm build
export DATABASE_URL='postgres://postgres:test@127.0.0.1:55432/workbench_test?sslmode=disable'
export PLATFORM_BASE_URL=http://127.0.0.1:4010
export REDIS_URL=redis://127.0.0.1:6379
PORT=3100 STATIC_DIR=dist go run ./cmd/workbench
```

Open <http://127.0.0.1:3100>. If the application exits because the database is not reachable, wait a few seconds for
Postgres to start and run it again.

For hot reload of the UI, run `pnpm dev` in another terminal and open <http://127.0.0.1:3000>; Vite forwards `/api` to
port 3100.

## Tests

```sh
pnpm check                         # go vet, go test -race, UI tests, type-check, build
go vet ./... && go test ./...      # Go only; no Docker needed, the database tests skip
pnpm test:ui                       # UI tests only
```

`pnpm check` uses `go test -race`, which needs a C compiler (`build-essential` on Ubuntu).

To include the database tests, start `test-postgres` as in [Run without the cluster](#run-without-the-cluster), then:

```sh
export TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55432/workbench_test?sslmode=disable'
go test -count=1 ./...
```

## Use it

The application is at <http://127.0.0.1:3120> in the cluster, or <http://127.0.0.1:3100> when running without it. Pick a
development identity:

| Identity | Clinic | Can write |
| --- | --- | --- |
| `dev-riverside-coordinator` | Riverside | yes |
| `dev-riverside-viewer` | Riverside | no |
| `dev-hillview-coordinator` | Hillview | yes |

Referrals worth trying:

| Referral | Shows |
| --- | --- |
| `rf-101` | ready |
| `rf-103` | needs information: no supporting letter |
| `rf-107` | unknown: documents unavailable |
| `rf-106` | lost response: confirm the task, then **Check again** |

### Test the API with Swagger

Swagger UI is served by the app at `/docs`. The page loads Swagger UI from a CDN, so it needs internet access. The
contract is `internal/docs/openapi.yaml`, also served at `/openapi.yaml`.

1. Click **Authorize**, enter a credential from the table above (just the token, without `Bearer `), click
   **Authorize**, then **Close**. Every call now sends it as the `Authorization: Bearer` header. To switch identity,
   click **Authorize** again, **Logout**, and enter another one.
2. Open an endpoint, click **Try it out**, fill in the parameters and click **Execute**. The response shows the status
   code, body and headers (for the worklist, look for `X-Cache`).
3. Things to try:
   - `GET /api/session`: clinic, role and `canWrite` come from the platform, not from you.
   - `GET /api/referrals` with `q=priya`, then `refresh=true`.
   - `GET /api/referrals/{id}` with `rf-103` (`needs_information`), `rf-107` (`unknown`), then `rf-111` as Riverside
     (404).
   - `PUT /api/referrals/{id}/review` with body `{"status":"in_progress","note":"waiting for the letter"}`; as the viewer
     it returns 403.
   - `POST /api/referrals/{id}/tasks` with `rf-106`, an `Idempotency-Key` such as `key-0000006` (8-100 letters, digits,
     hyphen or underscore) and body `{"title":"Call the patient","note":"Confirm the date."}`. The first call returns
     504 `outcome_unknown`; Execute again with the same key and body to get 200 with `replayed: true`. Changing the body
     with the same key returns 409.
4. Swagger also lists the test-only `/admin/seed` and `/admin/reset`. They work only when the app runs with
   `ENABLE_ADMIN=true`. Without it they answer **405 Method Not Allowed** (the request falls through to the page
   route, which accepts only GET). The cluster deployment does not set it, so to use them against the Pods see
   [Run the admin endpoints in the cluster](#run-the-admin-endpoints-in-the-cluster-demo-only).

Or with curl:

```sh
curl -s -H "Authorization: Bearer dev-riverside-coordinator" http://127.0.0.1:3120/api/session
curl -si -H "Authorization: Bearer dev-riverside-coordinator" http://127.0.0.1:3120/api/referrals | grep -i x-cache
```

`X-Cache` shows `miss`, then `hit`; `?refresh=true` shows `refreshed`.

### Run the admin endpoints in the cluster (demo only)

`POST /admin/seed` (loads demo data, 201) and `POST /admin/reset` (deletes all data, 204) need no credential, so
they are off in the cluster by default. To use them against the Pods for a local demo, turn the flag on, use them,
and turn it off again. The `k` alias is defined in [Run in the local cluster](#run-in-the-local-cluster).

1. Turn it on. This adds the variable to the Deployment and restarts both replicas, one at a time:

   ```sh
   k set env deploy/referral-workbench ENABLE_ADMIN=true
   k rollout status deploy/referral-workbench
   ```

2. Check it took effect. The app logs a warning at startup:

   ```sh
   k logs deploy/referral-workbench --tail=20 | grep -i "admin endpoints"
   ```

3. Make sure the forward is running (`pnpm app:forward`), then call the endpoints, or use **Try it out** in Swagger at
   <http://127.0.0.1:3120/docs>:

   ```sh
   curl -si -X POST http://127.0.0.1:3120/admin/seed     # 201
   curl -si -X POST http://127.0.0.1:3120/admin/reset    # 204
   ```

   Both write to the shared Postgres, so it does not matter which replica answers. `reset` removes all application
   data, so seed again afterwards.

4. Turn it off when you are done (the trailing `-` removes the variable):

   ```sh
   k set env deploy/referral-workbench ENABLE_ADMIN-
   k rollout status deploy/referral-workbench
   ```

   The endpoints answer 405 again. Re-running `bash k8s/deploy.sh` does not reliably remove the variable, so use the
   command above.

Never leave this on outside a local cluster: anyone who can reach the app can wipe the data.

## Configuration

| Variable | Meaning |
| --- | --- |
| `PLATFORM_BASE_URL` | platform origin (ConfigMap in the cluster) |
| `DATABASE_URL` | Postgres connection string (Secret in the cluster) |
| `REDIS_URL` | Redis URL; required to start, but the app keeps working if Redis is down |
| `PORT`, `HOST` | listen address (default 127.0.0.1:3000; the image uses 3000) |
| `STATIC_DIR` | built UI directory (`/app/dist` in the image) |
| `WORKLIST_CACHE_TTL` | worklist cache lifetime, default 60s |
| `LOG_LEVEL` | `debug`, `info` (default), `warn` or `error` |
| `ENABLE_ADMIN` | test-only `/admin/seed` and `/admin/reset`; off by default; in the cluster only temporarily, see [above](#run-the-admin-endpoints-in-the-cluster-demo-only) |

## Troubleshooting

- `kubectl` says `localhost:8080 ... refused`: use the `k` alias or `export KUBECONFIG=$PWD/.local/kubeconfig`.
- A replica stays `0/1`: `k describe pod <pod>` and `k logs <pod>`; `/readyz` names the failing dependency (`platform` or
  `database`). `/healthz` only says the process is alive. Fix the source YAML (for example the platform origin in
  `k8s/application/workbench.yaml`), then `bash k8s/deploy.sh && k rollout restart deploy/referral-workbench`.
- `Docker is not reachable`: start Docker; on WSL2, enable the WSL integration for your distribution.
- The UI build or tests fail after switching between Windows and WSL2 in the same folder: `node_modules` holds
  platform-specific binaries, so delete it and run `pnpm install --frozen-lockfile` again.

## Stop and clean up

```sh
pkill -f port-forward                    # or Ctrl+C the forward
docker rm -f test-postgres test-redis    # only if you started them
pnpm cluster:down                        # deletes the kind cluster and ALL its data (reviews, tasks, Secret)
```

Reset only the data and keep the cluster:

```sh
k exec postgres-0 -- psql -U workbench -d workbench -c 'truncate reviews, task_operations'
k exec deploy/redis -- redis-cli flushall
```

Do not commit `.local/`, kubeconfigs, `node_modules` or build output.

## Limitations

- One Postgres and one Redis Pod: no high availability or backups.
- Redis has no password or network policy, and cached patient names sit unencrypted for up to one cache lifetime.
- Concurrent cache misses are not coalesced.
- Conflicting review edits are resolved by last write wins.
- The mock platform keeps tasks in memory and forgets them when it restarts.
- UI tests run in jsdom; there are no browser tests.
- The development identities select a mock user. They are not real authentication.

## More

- [System design](system-design.md): components and request flows.
- [Design decisions](DECISIONS.md): what was chosen, the alternatives and why.
- [Redis cache](redis.md): what is cached and how failures behave.
