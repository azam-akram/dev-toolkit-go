# System design

High-level structure and call flows. The diagrams are Mermaid: GitHub renders them directly, and VS Code renders them
with a Mermaid-capable Markdown preview.

## 1. Components

```mermaid
flowchart LR
    subgraph Browser
        UI[React UI<br/>token in memory]
    end

    subgraph K8s["Kubernetes namespace referral-workbench"]
        SVC[Service<br/>referral-workbench]
        subgraph Pods["Deployment, 2 replicas"]
            A[Pod A<br/>Go backend + built UI]
            B[Pod B<br/>Go backend + built UI]
        end
        PG[(Postgres<br/>reviews, task_operations)]
        RD[(Redis<br/>worklist cache)]
        PL[Platform, mocked locally<br/>sessions, referrals, patients,<br/>documents, tasks]
    end

    UI -->|HTTP, Bearer token| SVC
    SVC --> A
    SVC --> B
    A & B -->|reviews, task attempts| PG
    A & B -->|worklist cache, 60 s TTL| RD
    A & B -->|every request, same token| PL
```

- The backend serves the built UI and the API from the same origin.
- The two replicas hold no state. Everything shared is in Postgres or Redis, so either replica can answer any request.
- The platform is the source of truth for identity and clinical data. Postgres holds only what this app adds: reviews
  and task attempts.

## 2. Layers inside the backend

```mermaid
flowchart LR
    H[handler<br/>HTTP, auth middleware,<br/>status codes] --> S[service<br/>rules, scope, caching,<br/>idempotency]
    S --> P[platformapi<br/>per-request, one credential]
    S --> ST[store<br/>Postgres]
    S --> C[cache<br/>Redis]
```

- **handler:** parses the request, runs `authenticate`, calls one service method, writes JSON or an error.
- **service:** the rules: write permission, clinic scope, the cache, readiness, task idempotency.
- **platformapi / store / cache:** the three outside systems. The service sees them through small interfaces
  (`Platform`, `Store`, `Cache`), so tests swap in fakes.

## 3. Authentication (every `/api` request)

```mermaid
sequenceDiagram
    autonumber
    participant UI as Browser (React)
    participant H as Handler (authenticate)
    participant PL as Platform

    UI->>H: any /api call, Authorization: Bearer token
    alt no Bearer header
        H-->>UI: 401 unauthenticated
    else has token
        H->>PL: GET /v1/session (token)
        alt platform rejects the token
            PL-->>H: 401
            H-->>UI: 401
        else session incomplete
            PL-->>H: missing user, clinic or role
            H-->>UI: 502 invalid_platform_response
        else valid
            PL-->>H: user, clinic, role
            Note over H: Caller = session + platform client,<br/>placed in the request context
            H->>H: run the route handler
        end
    end
```

There is no server-side session: identity is asked of the platform on every request. Clinic and role never come from
the client.

## 4. Worklist (with the Redis cache)

```mermaid
sequenceDiagram
    autonumber
    participant UI as Browser
    participant S as Service.Worklist
    participant RD as Redis
    participant PL as Platform
    participant PG as Postgres

    UI->>S: GET /api/referrals?q=...&refresh=...
    alt refresh not requested
        S->>RD: GET worklist:{clinic}:v1
        alt hit
            RD-->>S: referrals + patients, fetchedAt
            Note over S: X-Cache: hit
        else miss
            RD-->>S: not found
            S->>PL: all referral pages, then each patient
            PL-->>S: referrals, patients
            S->>RD: SET (60 s TTL), only if every patient loaded
            Note over S: X-Cache: miss
        else Redis error or timeout (250 ms)
            RD--xS: error
            S->>PL: all referral pages, then each patient
            Note over S: skip the write<br/>X-Cache: unavailable
        end
    else refresh requested
        S->>PL: all referral pages, then each patient
        S->>RD: SET, replaces the entry
        Note over S: X-Cache: refreshed
    end
    S->>PG: list reviews for the clinic
    PG-->>S: review statuses
    Note over S: merge status fresh (never cached),<br/>then filter by the search text
    S-->>UI: items, total, cache info
```

- Only the platform data is cached. Review status is read from Postgres on every request.
- The key includes the clinic from the session, so one clinic can never get another's entry.
- A Redis outage costs one bounded attempt and never fails the request.

## 5. Referral detail and readiness

```mermaid
sequenceDiagram
    autonumber
    participant UI as Browser
    participant S as Service.Referral
    participant PL as Platform
    participant PG as Postgres

    UI->>S: GET /api/referrals/{id}
    S->>PL: referral {id}
    alt not in caller's clinic
        PL-->>S: 404
        S-->>UI: 404 (reveals nothing)
    else found
        PL-->>S: referral
        S->>PL: patient
        S->>PL: documents
        Note over S: the two lookups are independent: a failure of one<br/>is reported as "unknown", never "missing",<br/>and the other still loads
        S->>PG: get review (clinic, referral)
        PG-->>S: review or none
        S-->>UI: referral, patient, documents, readiness, review
    end
```

## 6. Saving a review

```mermaid
sequenceDiagram
    autonumber
    participant UI as Browser
    participant S as Service.SaveReview
    participant PL as Platform
    participant PG as Postgres

    UI->>S: PUT /api/referrals/{id}/review {status, note}
    alt caller is a viewer
        S-->>UI: 403 forbidden
    else invalid status or note too long
        S-->>UI: 400 invalid_review
    else
        S->>PL: referral {id} (scope check)
        alt outside the clinic
            PL-->>S: 404
            S-->>UI: 404
        else allowed
            S->>PG: upsert (clinic, referral), last write wins
            PG-->>S: saved review (who, when, version)
            S-->>UI: 200 review
        end
    end
```

## 7. Creating a task (explicit confirmation and lost-response recovery)

```mermaid
sequenceDiagram
    autonumber
    participant UI as Browser
    participant S as Service.ConfirmTask
    participant PG as Postgres
    participant PL as Platform

    Note over UI: coordinator edits the draft, then clicks Confirm.<br/>UI creates one Idempotency-Key for this attempt.
    UI->>S: POST /api/referrals/{id}/tasks + Idempotency-Key
    S->>S: viewer? 403. Bad key or draft? 400.
    S->>PL: referral {id} (scope check)
    S->>PG: BeginTask: insert attempt, state pending
    alt same key, different content
        S-->>UI: 409 idempotency_conflict
    else same key already confirmed
        S-->>UI: 200 original receipt, replayed: true
    else
        S->>PL: POST /v1/tasks (same key)
        alt platform answers with a receipt
            PL-->>S: task id, createdAt
            S->>PG: mark confirmed
            S-->>UI: 200 receipt
        else platform refuses (4xx)
            PL-->>S: 4xx
            S->>PG: mark rejected
            S-->>UI: the refusal
        else timeout, 5xx or unreadable answer (rf-106)
            PL--xS: no answer (task may exist)
            S->>PG: mark uncertain
            S-->>UI: 504 outcome_unknown
        end
    end
```

### Retry after a lost answer

```mermaid
sequenceDiagram
    autonumber
    participant UI as Browser
    participant S as Service (any replica)
    participant PG as Postgres
    participant PL as Platform

    Note over UI: UI shows "outcome unknown", no success message.<br/>User clicks "Check again".
    UI->>S: POST /tasks, SAME key, SAME body
    S->>PG: BeginTask finds the stored attempt (uncertain)
    S->>PL: POST /v1/tasks, same key
    Note over PL: the platform recognises the key<br/>and returns the original task
    PL-->>S: the original receipt
    S->>PG: mark confirmed
    S-->>UI: 200 receipt (one task exists)
```

The attempt is stored before the platform is called. That stored row, plus the key, is what makes the retry safe, even
through a different replica. The platform's contract is that repeating a
key with the same content returns the original `{task, replayed}` receipt, and a changed body is a 409; the service
applies the same 409 rule before it calls the platform.

## 8. Health and readiness

```mermaid
flowchart LR
    K[Kubelet] -->|liveness| HZ["/healthz<br/>process answers, checks nothing outside"]
    K -->|readiness| RZ["/readyz"]
    RZ --> PLC[Platform reachable?]
    RZ --> PGC[Postgres reachable?]
    RZ -. not checked .-> RDC[Redis]
```

- A dependency outage never makes Kubernetes restart a healthy process (liveness checks nothing external).
- A Pod that cannot reach the platform or Postgres is taken out of the Service (readiness fails) but not restarted.
- Redis is only a cache, so it is not part of readiness.

## 9. Where each concern lives

| Concern | Where |
|---|---|
| Who is the caller, role, clinic | Platform, asked on every request ([auth.go](./internal/handler/auth.go)) |
| Write permission | `Caller.CanWrite()` in the service, applied to every write |
| Clinic scope | Platform answers 404 for other clinics; the cache key and the review key include the clinic |
| Shared state between replicas | Postgres (reviews, task attempts), Redis (worklist) |
| Duplicate-task protection | Attempt stored before the platform call, plus the Idempotency-Key |
| Bounded cache staleness | 60 s TTL plus the Refresh button |
| Cache outage | 250 ms bound, request falls back to the platform |
