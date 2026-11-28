---
name: add-api-endpoint
description: Use when adding or changing an Arilbox REST endpoint in internal/api (Go net/http). Covers spec-first design, request/response types, validation, auth and CSRF middleware, error mapping, audit logging and the required httptest tests.
---

# Adding an API endpoint

The REST API is the only way the UI (and any future CLI) talks to the daemon. Its shape is part of
the product, documented in `SPEC.md` §7. The spec and the code change together.

## Steps

### 1. Spec first

- Find the endpoint in `SPEC.md` §7. If it isn't there, **add it to the spec in the same change**
  (method, path, purpose, request, response, status codes).
- Base path `/api/v1`. Resources are plural nouns (`/containers/{name}/snapshots`); non-CRUD
  actions are `POST` sub-paths (`/containers/{name}/start`).

### 2. Routing

Use the standard library router with method and path patterns:

```go
mux.Handle("POST /api/v1/containers/{name}/start", s.mutating(s.handleContainerStart))
```

Read path values with `r.PathValue("name")`, then validate immediately into a `core` type.
No third-party router.

### 3. Types

- Request and response structs live in `internal/api`, with `json:"snake_case"` tags.
- Decode requests with a shared helper that uses `http.MaxBytesReader` (e.g. 1 MiB) and
  `json.Decoder.DisallowUnknownFields()`, and rejects trailing data. Unknown field or bad JSON
  → 400.
- Convert request strings into validated `core` types right away; handlers never pass raw strings
  further.
- Timestamps are RFC 3339 UTC. Sizes carry units in the field name (`memory_mb`, `disk_gb`).
- Never include secrets in responses (password hashes, tokens, `secret` app settings).

### 4. Auth and CSRF

- Every endpoint requires a valid session **except** `POST /auth/login` and the first-run setup.
- Every mutating method (`POST`, `PATCH`, `PUT`, `DELETE`) requires the header
  `X-Arilbox-Request: 1`; missing → `403 csrf_failed`.
- Use the shared middleware (`s.authed`, `s.mutating`); don't check cookies by hand in a handler.

### 5. Behaviour

- Fast reads (list, get, stats) respond directly with 200.
- Anything slow or host-changing becomes a **job** — follow the `add-job` skill — and returns
  `202 {"job_id": "…"}` after validation.
- Validation and conflict checks happen **before** the job is created.
- Pass `r.Context()` to fast calls; jobs get their own context from the runner (a request
  context ends when the response is sent).

### 6. Errors

Handlers return errors to one shared writer that maps them with `errors.Is` / `errors.As` to the
standard body `{"error": {"code", "message"}}`:

| Status | When | Example `code` |
|---|---|---|
| 400 | Invalid input | `invalid_name`, `invalid_request` |
| 401 | Not logged in | `unauthenticated` |
| 403 | CSRF header missing | `csrf_failed` |
| 404 | Unknown resource | `container_not_found` |
| 409 | Exists, wrong state, busy | `container_exists`, `container_running`, `target_busy` |
| 500 | Unexpected | `internal_error` (details only in logs, with `request_id`) |

Error `code`s are stable `snake_case` strings; the UI translates by code, so never rename one.
`message` is English and contains no stderr, paths or stack traces.

### 7. Audit log

Every mutating request writes an audit entry: user, action (`container.create`), target, time,
result. Failed logins are audited too.

### 8. Frontend client

If `web/` exists, add or update the typed call in `web/src/lib/api.ts` so the UI uses the same
request/response shapes.

## Tests (required)

Table-driven tests with `httptest.NewRecorder` against the `Mock` backend and in-memory SQLite:

- [ ] Success response and body shape.
- [ ] 400 for an invalid name and for an unknown JSON field.
- [ ] 401 without a session.
- [ ] 403 without `X-Arilbox-Request` (mutating endpoints only).
- [ ] 404 for an unknown resource.
- [ ] 409 for each conflict the endpoint can hit.
- [ ] Audit entry written (mutating endpoints only).
- [ ] For job endpoints: 202 with a `job_id`, and the job is visible via `GET /jobs/{id}`.
- [ ] `go test -race ./internal/api/...` passes.

## Checklist before finishing

- [ ] `SPEC.md` §7 matches the implementation.
- [ ] No secret fields in any response.
- [ ] `go vet`, `staticcheck` and `go test -race ./...` are clean.
