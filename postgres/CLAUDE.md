# CLAUDE.md

This file provides guidance to Claude Code when working with the `postgres` package. See also the root `CLAUDE.md`.

## Overview

The PostgreSQL implementation of `manager.DB`, using `pgxpool` for connection pooling. It may import `storage` and `types`, but not `manager`, `restapi` or `insights` (enforced by `depguard`).

Until v0.11 it was a separate module, `github.com/slackmgr/plugins/postgres`. Its history and changelog are in the `slackmgr/plugins` repo.

## Integration tests

They need PostgreSQL 17 on `localhost:5432` with user `postgres`, password `qwerty` and database `slack_manager` (`docker compose up -d` in the root of the repo). They use prefixed table names (`__*_integration_test`) and clean up after themselves.

```bash
go test -tags=integration -run TestName ./postgres
```

## Architecture

**Core components:**

- **`client.go`** — Core PostgreSQL client implementing `manager.DB`. Init flow: `New(opts...)` → `Connect(ctx)` → `Init(ctx, skipSchemaValidation bool)`. `Connect` establishes the pgxpool connection; `Init` runs pending schema migrations (via `runMigrations` / `applyMigration`) and starts the background TTL cleanup goroutine. The `skipSchemaValidation` parameter is ignored, and only kept so that existing callers compile. `Close(ctx)` stops the goroutine and closes the pool.

- **`options.go`** — Functional options: connection config (`WithHost`, `WithPort`, `WithUser`, `WithPassword`, `WithDatabase`, `WithSSLMode`, SSL cert paths), pool tuning (`WithPool*`), table names (`WithIssuesTable`, `WithSchemaMigrationsTable`, etc.), `WithStatementTimeout` (main pool, applied in `AfterConnect`; `applyMigration` disables it with `SET LOCAL`), TTL config (`WithAlertsTimeToLive`, `WithIssuesTimeToLive`, `WithTTLCleanupInterval`, `WithTTLCleanupDisabled`), and insights config (`WithInsightsEnabled`, `WithInsightsEventsTable`, `WithInsightsRetention`, `WithInsightsPoolMaxConnections`, `WithInsightsStatementTimeout`, `WithInsightsReadStatementTimeout`). Defines the `migration` struct and `migrations()` method that returns the ordered list of schema migrations.

- **`insights_writer.go`** — Insights write side on `Client`: `InsightsSink`, `WriteInsightsEvents` (`CopyFrom` on the dedicated insights pool), the `attrs` JSON layout owned by this package (`insightsAttrs`), and daily partition maintenance (`maintainInsightsPartitions`: create yesterday..today+3, drop beyond retention; each step in its own tx under `pg_try_advisory_xact_lock(insightsPartitionLockKey)`; run at the end of `Init`, then hourly in a goroutine drained by `Close`; errors logged, never fail `Init`). Uses the injectable clock `options.nowFn`.

- **`insights_rollup.go`** — Run by the same goroutine (first after `insightsRollupFirstDelay`, then every `insightsRollupInterval`; both overridable in tests via `SetRollupTiming`): `ensureInsightsPartitionIndexes` builds the indexes that migrations create `ON ONLY` the parent (`options.insightsPartitionIndexes`: the migration 6 type index and the migration 7 partial covering issue index) on partitions that lack them, one partition per tx, and attaches them to the parent index (lock timeouts are skipped and retried); `rollupInsights` maintains the hourly counts (`<table>_hourly`) and their covered range (`<table>_hourly_state`, single row): retention delete, then 6-hour chunks from `covered_to - 2h` to the last hour that ended 5 minutes ago, each chunk replacing its hours and extending `covered_to` in one tx. All under the partition advisory lock, with `SET LOCAL statement_timeout = '60s'`.

- **`insights_reader_rollup.go`** — `countStatement`: distinct counts as `SELECT DISTINCT` + outer `COUNT`; counts that only use the rollup dimensions/filters (`rollupEligible`) read the covered whole hours from `<table>_hourly` and the head/tail of the range from the events (`UNION ALL`). The covered range is cached per reader for a minute; a missing table or privilege (42P01/42501) or no state row means events only.

- **`insights_reader.go`** — `insightsQueries` (shared SQL for `storage.InsightsReader`: whitelisted dimension/aggregate expressions, bind parameters only, keyset pagination on `(occurred_at, id)`), used by `Client.InsightsReader()` (insights pool) and the standalone read-only `InsightsReader` (`NewInsightsReader`, `Connect`, `Close`, `CheckSchema`). The standalone reader never runs migrations/DDL or goroutines; its pool has `default_transaction_read_only=on`. Read-only consumers must not call `Client.Init`.

- **`db_integration_test.go`**, **`insights_queries_integration_test.go`** — Integration tests (build tag `integration`) of the whole `manager.DB` implementation and of the insights queries (`runInsightsTests`, run with both readers). They share the `client` set up by `TestMain` in `client_integration_test.go`, and some drop all data, so they cannot run in parallel. CI runs them in the `Integration` job of `ci.yml`.

- **`export_test.go`** — Exports internal symbols (`validateTableName`, `getIssueInsertSQL`, etc.) for use in `_internal_test.go` files.

**Database schema:**

Eight tables (names configurable via `With*Table` options; the hourly tables are named after the events table):
- `issues` — with correlation IDs, open/closed state, TTL (`expires_at`)
- `alerts` — with TTL (`expires_at`)
- `move_mappings` — issue move tracking between channels
- `channel_processing_state` — per-channel processing timestamps
- `insights_events` — insights events (migration 4; migration 5 added the `client` column and `(client, occurred_at)` index), `PARTITION BY RANGE (occurred_at)` with daily partitions `<table>_pYYYYMMDD` managed by the writer `Client` (no default partition). Columns for filterable fields, nullable `attrs` JSONB for the rest. Table name must be an identifier of at most 40 chars. Always created, even when insights is disabled, to keep migrations linear. `dropStatements()` drops it (CASCADE drops partitions).
- `insights_events_hourly`, `insights_events_hourly_state` — hourly counts by (hour, type, reason, channel_id, client) and their covered range (migration 6, which also adds the `(type, occurred_at) INCLUDE (issue_id)` index on the events parent `ON ONLY`, and grants SELECT on the new tables to roles that can read the events table; migration 7 adds the partial covering `<table>_issue_events_idx` for the issue lifecycle types, which needs custom plans, hence `plan_cache_mode=force_custom_plan` on both insights pools)
- `schema_migrations` — tracks applied migration versions (`version INTEGER PRIMARY KEY`, `applied_at TIMESTAMPTZ`)

Unique indexes (migration 2) enforce one open issue per channel and correlation ID, one issue per channel and Slack post ID, and one move mapping per channel and correlation ID; all lookups use them, and migration 8 dropped the redundant non-unique ones.

The `issues`, `alerts` and `move_mappings` tables have a `version` column and an `attrs` JSONB column for the serialised entity. `channel_processing_state` has a `version` column, and stores its fields in columns of their own.

**Insights** is opt-in (`WithInsightsEnabled`): a second pgxpool (`slackmgr-insights`, own `statement_timeout`, `synchronous_commit=off`) is created in `Connect` and closed in `Close`; the main pool is never used for insights.

**Adding a future migration:** append a new `migration{version: N, stmts: [...]}` entry to `migrations()` in `options.go`. Migrations are applied in order, each exactly once, under a `pg_advisory_xact_lock`.

**TTL:** Closed issues expire after 180 days; alerts after 30 days (both configurable). A background goroutine (started by `Init`, stopped by `Close`) deletes expired rows on a configurable interval (default 1 hour), in batches (`WithTTLCleanupBatchSize`, default 5000) using `FOR UPDATE SKIP LOCKED` so multiple instances don't block each other. Expired records are excluded from reads regardless of whether the cleanup goroutine runs.

## Dependencies

- `github.com/jackc/pgx/v5` — PostgreSQL driver with connection pooling
- `github.com/pashagolub/pgxmock/v4` — Mock PostgreSQL connections for unit tests
- `github.com/stretchr/testify` — test assertions
