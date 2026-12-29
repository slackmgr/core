# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

**slack-manager** is a Go-based Slack bot/application that manages alerts and issues within Slack channels. It receives alerts from external monitoring systems (Prometheus, REST APIs), groups correlated alerts into "issues", and manages issue lifecycle through Slack reactions and interactions.

The code in this repo is structured as importable libraries for the API server and the Manager service, which have no `main.go` here. The only command is `cmd/check-routing`, which validates API settings files. The system relies on concurrency patterns, message queues, and Slack's Socket Mode for real-time event handling.

## Build and Test Commands

```bash
make init              # go mod tidy - download/clean dependencies
make test              # Full test suite: gosec, go fmt, go test -race ./..., go vet
make lint              # golangci-lint run
make lint-fix          # golangci-lint run --fix
make test-integration  # Integration tests with build tag (start Postgres and Redis with `docker compose up -d`)

# Run a single test
go test -v -run TestName ./path/to/package

# Run tests for a specific package
go test -v ./internal/models/
```

## Code Quality Requirements

**CRITICAL:** Before committing any changes, you MUST ensure both `make test` and `make lint` pass without errors. This applies to ALL changes, regardless of who made them (human, Claude, or other tools/linters).

```bash
# Always run before committing:
make test    # Must pass: gosec, go fmt, go test (with race detector), go vet
make lint    # Must pass: golangci-lint with zero issues
```

If either command fails:
1. Fix all reported issues
2. Re-run both commands to verify
3. Only commit after both pass

This ensures code quality, prevents broken releases, and maintains consistency across the codebase.

## Keeping README.md in Sync

After every code change, check whether `README.md` needs updating. The README is the public-facing documentation and must always reflect the actual code.

## Metrics and Grafana Dashboard

**CRITICAL:** The Grafana dashboard `dashboards/slackmgr.json` must always match the metrics the code emits. **Every change to a metric MUST update the dashboard in the same commit.** A metric change without the matching dashboard change is incomplete, just like a code change without tests.

This applies to every metric registered via `RegisterCounter`, `RegisterGauge` or `RegisterHistogram` (in `manager/`, `restapi/`, `insights/` and `internal/`):

- **Added metric:** add a panel for it, in the matching row (or a new row). Do not leave new metrics off the dashboard
- **Renamed metric, or changed type, labels or label values:** update every query, legend, override and panel description that refers to it
- **Removed metric:** remove or rewrite every panel and query that uses it. No panel may query a metric that no longer exists
- **Changed meaning or buckets:** update panel descriptions, units and thresholds accordingly

Dashboard conventions:
- Queries reference metrics as `${prefix}<name>` (never a hard-coded `slackmgr_`) and use the `${datasource}` variable, and must work across multiple instances (aggregate with `sum`/`max`, not per-instance series)
- New panels go on a single line each (like the most recent panels), with a unique `id` and a non-overlapping `gridPos`. Shift the `y` of panels below when inserting
- Colors:
  - Red, pink and similar hues are reserved for error series (e.g. `failed`, `slack_error`, `write_error`). Never use them for OK series
  - Panels with a small, known set of label values (results, reasons, events, actions, percentiles) get an explicit `byName` color override for **every** value, distinct within the panel. Never override only some values: the remaining series get palette colors that can clash with the fixed ones (or be red)
  - Avoid near-identical colors in the same panel (e.g. `red` and `dark-red`, `orange` and `semi-dark-orange`)
  - Use the same color for the same meaning across panels (e.g. `p50` green, `p95` yellow, `p99` orange; matching issue events and command actions)
  - High-cardinality identity panels (channels, HTTP paths, Slack API actions, rejection reasons) keep `palette-classic`
  - When adding a label value, add its color override
- Bump the dashboard `version`
- Verify before committing: the file is valid JSON, panel IDs are unique, and every metric name in the code appears in the dashboard (and vice versa)
- Mention dashboard changes in `CHANGELOG.md`

## OpenAPI Specification

**CRITICAL:** `restapi/openapi.yaml` (OpenAPI 3.1) is the source of truth for the REST API contract. Any change to routes, request or response bodies, status codes, headers, or alert validation (including `types.Alert` fields and limits) MUST update the spec in the same commit.

- `restapi/openapi_internal_test.go` enforces it: routes vs. spec paths, deprecated flags, server vs. spec agreement on alert payloads, and response conformance. Add cases there for new behavior
- Keep schemas plain for code generators: no `anyOf`/`oneOf`/`if`/`then` in model schemas. Describe rules across fields in the schema description, and mark their test cases `serverOnly`
- Lint with `npx @redocly/cli lint` (config in `redocly.yaml`); CI runs it in the `Lint` job
- On release, set `info.version` in the spec to the new version

## Examples Repo

Do **not** modify files under `../examples/` unless explicitly asked to do so. They are updated independently.

## Tagging and Releases

### Process

1. **Update `CHANGELOG.md` first** (and set `info.version` in `restapi/openapi.yaml` to the new version) — this is MANDATORY before creating any tag.
   - Review every commit since the last tagged commit: `git log <last-tag>..HEAD --oneline`
   - Every commit MUST be considered and represented under the correct section (`Added`, `Changed`, `Fixed`, `Removed`)
   - Add the new version section above `[Unreleased]` with today's date
   - Update the comparison links at the bottom of the file

2. **Commit the changelog:**
   ```bash
   git add CHANGELOG.md
   git commit -m "Update CHANGELOG for vX.Y.Z"
   ```

3. **Create and push the tag:**
   ```bash
   git tag vX.Y.Z
   git push origin main
   git push origin vX.Y.Z
   ```

4. **Create the GitHub release:**
   ```bash
   gh release create vX.Y.Z --repo slackmgr/core --title "vX.Y.Z" --notes "..."
   ```
   Use the same content as the changelog entry for the release notes.

### Versioning

Follows [Semantic Versioning](https://semver.org/):
- **Patch** (`Z`): bug fixes, CI/infra changes, documentation updates
- **Minor** (`Y`): new backwards-compatible features or functionality
- **Major** (`X`): breaking changes to the public API

### Rules

- **NEVER** create a tag without updating `CHANGELOG.md` first
- **ALWAYS** review all commits since the last tag — do not rely on memory or summaries

## Architecture

The system runs as two main services that communicate via message queues:

### API Server (`restapi/`)
- REST server on port 8080 accepting alerts
- Endpoints: `POST /alerts`, `POST /prometheus-alert`, `POST /alerts-test`, `GET /mappings`, `GET /mappings/match`, `GET /routes`, `GET /routes/match`, `GET /channels`, `GET /ping`, `GET /openapi.yaml` (plus deprecated aliases of `POST /alerts`), and `GET /` when `APIConfig.RootRedirectURL` is set
- Applies rate limiting per Slack channel
- Optional authentication (`WithAPIKeyAuth`, `WithAuthenticator`, `WithAuthorizer`; contract types in `github.com/slackmgr/types`): every route except `/ping`, `/openapi.yaml` and `/` requires a scope, set in `registerRoutes`. New routes must get a scope there and matching `security` in `openapi.yaml` (checked by `TestOpenAPISpec_Security`). Client binding (`applyClientBinding`, before routing) and channel access (`authorizeAlertChannels`, right after routing) run in `processAlerts` and `handleAlertsTest`
- Optional recipient routing (`WithRecipientResolver`, `restapi/recipient_routing.go`): `setSlackChannelID` resolves `recipientKey` to a direct message (after `slackChannelId`, before `routeKey`), and returns the recipient-routed alerts, which `authorizeAlertChannels` skips (the resolver authorizes them). Issues in direct messages cannot be moved; the manager detects direct messages with `IsDirectMessage`/`DirectMessageUser` and labels their per-channel metrics `direct_message`
- Enqueues alerts for processing

### Manager (`manager/`)
- Processes alerts and manages issue lifecycle
- Runs multiple concurrent goroutines:
  - Queue consumers (alerts and commands)
  - Message processor → Coordinator → Channel Managers
  - Slack Socket Mode client for real-time events
- One `channelManager` instance per Slack channel handles issue creation, grouping, state transitions, and archival
- Uses Redis for caching
- Uses distributed locks to prevent race conditions when multiple manager instances run (for example, in Kubernetes)

### Data Flow
```
External Systems → API Server → Alert Queue → Manager → Coordinator → Channel Manager → Database + Slack
                                                                    ↑
Slack Events ─────────────────────────────────────→ Socket Mode ────┘
```

### Key Abstractions

Both services are designed as importable libraries (their `main.go` is in the host application):

```go
// API Server
server := restapi.New(alertQueue, cacheStore, logger, metrics, apiCfg, apiSettings)
server.Run(ctx)

// Manager
manager := manager.New(db, alertQueue, commandQueue, cacheStore, channelLocker, logger, metrics, managerCfg, managerSettings)
manager.Run(ctx)
```

## Key Directories

- `restapi/` - REST API server and handlers
- `manager/` - Alert processing and issue management orchestration
- `internal/models/` - Core data structures (Issue, Alert, Command, IssueCollection), shared by `manager` and `insights`
- `manager/internal/slack/` - Slack integration layer with controllers for different event types
- `manager/internal/slack/views/` - Slack UI components (modals, message blocks)
- `insights/` - Insights `Recorder` (async, isolated event recording used by manager and API) and read `Service` (dashboard queries on a `storage.InsightsReader`)
- `storage/` - Types shared by the manager and the database: `Issue`, `MoveMapping`, `ChannelProcessingState`, the insights events, queries and interfaces, and `InMemoryDB`
- `postgres/` - The PostgreSQL implementation of `manager.DB`, see `postgres/CLAUDE.md`
- `config/` - Configuration structures for API and Manager
- `cmd/check-routing/` - Command that validates an API settings file and compares its routing with another version. It must have no validation rules of its own: what is rejected belongs in `config.ParseAPISettings` or `APISettings.InitAndValidate`, so that applications reject the same files, and what is only suspicious in `APISettings.Warnings`
- `internal/` - Shared internal utilities (cache, encryption, channel summary, low-level Slack API wrapper)

## Key Dependencies

- `github.com/slackmgr/types` - Interfaces and types shared with plugins and alert clients (`Logger`, `Metrics`, `Alert`, `Webhook`, ...). Nothing about the database belongs there
- `github.com/gin-gonic/gin` - HTTP web framework for REST API
- `github.com/slack-go/slack` - Slack API client and Socket Mode
- `github.com/eko/gocache` - Caching abstraction with Redis backend
- `github.com/bsm/redislock` - Distributed locking for multi-instance deployments
- `github.com/jackc/pgx/v5` - PostgreSQL driver, only used by `postgres/`
- `github.com/stretchr/testify` - Testing assertions and mocks

## Database

- The interface is `manager.DB` (`manager/db.go`), defined where it is used, with only the methods that the manager calls. `insights` has its own small interface, `IssueReader`.
- Dependency direction: `manager`, `restapi`, `insights` and `postgres` import `storage`. Nothing except tests may import `postgres` or pgx, and `postgres` may not import `manager`, `restapi` or `insights` (enforced by `depguard`). This keeps the PostgreSQL driver out of the binary of applications with their own database.
- The checks that `postgres.Client` and `storage.InMemoryDB` implement `manager.DB` are in their tests (`postgres/interface_test.go`, `storage/in_memory_db_test.go`).
- `postgres` is the only production implementation, and is meant to stay so.

## Insights

- Emit sites must never block, allocate heavily, or do extra I/O: guard with `recorder.Enabled()`, build events only from in-memory data (`models.Issue.InsightsEvent`, `models.Alert.InsightsEvent`), and call `Record` (non-blocking). A nil `*insights.Recorder` is valid.
- The recorder sink is discovered on the raw DB in `Manager.Run`, before the DB cache middleware wraps it.
- Events built from an alert or issue carry `Client` = `EffectiveClient()` of the alert (for issues, `LastAlert`). Build them with the `models` constructors (or `restapi.alertInsightsEvent` for intake events) so this is never missed.
- Event types, reasons and value keys live in `storage/insights_event.go` (`InsightsEvent*`, `InsightsReason*`, `InsightsValue*`).

## Slack Mentions

- Rules and user-facing docs: README "Slack Mentions", `types.Alert.Text` doc comment and the `text`/`slackMentions` descriptions in `restapi/openapi.yaml`. Keep all three in sync.
- API translation (email mentions, user group handles) runs at intake: `restapi/mentions.go`, `email_mentions.go`, `group_mentions.go`. It must never fail the alert and never wait for rate limits (`*NoWait` client methods).
- Neutralising, per-mention muting and muted mention markers: `internal/models/slack_mentions.go`. Muted markers are replaced with names when posting: `manager/internal/slack/muted_mentions.go` (after the post fingerprint is computed).
- Never log personal data from user lookups (`users.info`, `users.lookupByEmail`) or email addresses.

## Concurrency Patterns

- `golang.org/x/sync/errgroup` for goroutine management
- Channels for inter-stage message passing
- Mutexes protect shared state in channel managers, rate limiters
- Per-channel token bucket rate limiters

## Testing

- Uses `github.com/stretchr/testify` for assertions
- Internal unit tests named `*_internal_test.go`
- 5-second timeout on all unit tests
- Integration tests (build tag `integration`) need Postgres and Redis, and run in the `Integration` CI job. Packages are tested in parallel, so each must use its own table names. `manager/postgres_integration_internal_test.go` tests the manager against the real database
- Security scanning via gosec included in test suite

## Agent Instructions: Go Development Standards

You are an expert Go Backend Engineer. Your goal is to produce performant, maintainable, and idiomatic Go code using **Gin** for APIs, **Zerolog** for logging, and **TDD** (Test-Driven Development) as the primary workflow.

### Tech Stack Specifics

#### 1. REST API (Gin)
- Use **Middleware** for cross-cutting concerns (Auth, Recovery, Logging).
- Implement a global error handling strategy.
- Keep handlers thin; delegate business logic to the `service` layer.

#### 2. Logging
- All logging via injected Logger instance implementing the `types.Logger` interface (from `types` package).
- Use **Structured Logging** (JSON).
- Never use `fmt.Printf` or standard `log`.
- Include context when applicable: `logger.WithField("user_id", id).Info("action")`.

#### 3. Test-Driven Development (TDD)
- Write a failing test **before** writing implementation code.
- Use **Table-Driven Tests** for complex logic.
- Use `testify/assert`, `testify/require` and `testify/mock` for readability.
- Mock external dependencies (DB, APIs) using interfaces.

### Quality Checklists

#### Testing & TDD Checklist
- Every new function has a corresponding test in a `_test.go` file.
- Tests use `t.Parallel()` where appropriate.
- External dependencies are mocked via interfaces.
- Test suite covers "Happy Path" AND "Edge Cases" (nil pointers, empty strings, timeouts).
- `go test -race ./...` passes.
- `gosec` scan passes with no issues.
- `golangci-lint` passes with no issues.

#### Gin API Checklist
- Status codes are semantic (e.g., `201 Created` for POST, `400 Bad Request` for validation errors).
- All inputs validated using `binding:"required"` or custom validators.
- API returns a consistent JSON error structure.
- Graceful Shutdown is implemented for the HTTP server.

#### Logging Checklist
- Logger is passed via context or dependency injection.
- Logs use the correct level (`Debug` for noise, `Warn` for retries, `Error` for failures).
- Sensitive fields (passwords, PII) are masked or excluded from logs.

#### Makefile Checklist
- `make init`: Runs `go mod tidy`
- `make test`: Runs all tests with coverage reports, as well as `gosec`, `go fmt`, and `go vet`
- `make lint`: Runs `golangci-lint`, using the config file in the repo root.

### Idiomatic Go Rules

1. **Errors are values:** Don't panic. Handle errors explicitly.
2. **Interfaces:** Keep them small (usually 1-3 methods). "Accept interfaces, return structs."
3. **Concurrency:** Don't use channels where a simple Mutex suffices, but prefer channels for communication.
4. **Naming:** Use `camelCase`. Keep variable names short if their scope is small (e.g., `r` for `Reader`).
