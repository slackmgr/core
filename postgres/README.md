# postgres

[![Go Reference](https://pkg.go.dev/badge/github.com/slackmgr/core/postgres.svg)](https://pkg.go.dev/github.com/slackmgr/core/postgres)

The PostgreSQL database of [Slack Manager](../README.md). Implements [`manager.DB`](../manager/db.go), using `pgxpool` for connection pooling.

It is part of the `github.com/slackmgr/core` module, but no other package in the module imports it, so applications with their own database do not get the PostgreSQL driver in their binary. It was a separate module, `github.com/slackmgr/plugins/postgres`, until v0.11: options, tables and data are the same.

## Installation

```bash
go get github.com/slackmgr/core
```

Requires Go 1.26+ and PostgreSQL 13+.

## Usage

```go
import (
    "github.com/slackmgr/core/postgres"
)

client := postgres.New(logger, // types.Logger
    postgres.WithHost("localhost"),
    postgres.WithPort(5432),
    postgres.WithUser("myuser"),
    postgres.WithPassword("mypassword"),
    postgres.WithDatabase("mydb"),
    postgres.WithSSLMode(postgres.SSLModeRequire),
)

if err := client.Connect(ctx); err != nil {
    log.Fatal(err)
}
defer client.Close(ctx)

if err := client.Init(ctx, false); err != nil {
    log.Fatal(err)
}
```

`Init` runs any pending schema migrations, then starts the background TTL cleanup goroutine (and, if insights is enabled, the insights partition maintenance, see [Insights](#insights)). It is idempotent — calling it multiple times on the same `Client` is safe.

## Configuration

All options are provided via `With*` constructor functions. Only `WithUser` and `WithDatabase` are required — everything else has a sensible default.

| Option | Default | Description |
|--------|---------|-------------|
| `WithHost(string)` | `"localhost"` | Database host |
| `WithPort(int)` | `5432` | Database port |
| `WithUser(string)` | *(required)* | Database user |
| `WithPassword(string)` | `""` | Database password |
| `WithDatabase(string)` | *(required)* | Database name |
| `WithSSLMode(SSLMode)` | `SSLModePrefer` | SSL connection mode |
| `WithSSLRootCert(string)` | `""` | Path to CA certificate file (for server verification) |
| `WithSSLCert(string)` | `""` | Path to client certificate file (for mutual TLS) |
| `WithSSLKey(string)` | `""` | Path to client private key file (for mutual TLS) |
| `WithIssuesTable(string)` | `"issues"` | Issues table name |
| `WithAlertsTable(string)` | `"alerts"` | Alerts table name |
| `WithMoveMappingsTable(string)` | `"move_mappings"` | Move mappings table name |
| `WithChannelProcessingStateTable(string)` | `"channel_processing_state"` | Channel processing state table name |
| `WithSchemaMigrationsTable(string)` | `"schema_migrations"` | Migration tracking table name |
| `WithStatementTimeout(time.Duration)` | `30s` | `statement_timeout` of the main pool: the server cancels statements that run longer. `0` keeps the server default. Schema migrations are not limited by it, and the insights pools have their own timeouts. |
| `WithAlertsTimeToLive(time.Duration)` | `30 days` | TTL applied to alert records. Must be greater than zero. |
| `WithIssuesTimeToLive(time.Duration)` | `180 days` | TTL applied to closed issue records. Open issues never expire. Must be greater than zero. |
| `WithTTLCleanupInterval(time.Duration)` | `1h` | How often the background goroutine physically deletes expired rows. Must be greater than zero. |
| `WithTTLCleanupBatchSize(int)` | `5000` | Maximum expired rows deleted per statement. Cleanup runs in batches, each its own short transaction, until no expired rows remain. Must be greater than zero. |
| `WithTTLCleanupDisabled()` | — | Disables the background TTL cleanup goroutine. Expired rows are excluded from reads but never physically deleted. |
| `WithInsightsEnabled()` | disabled | Enables the insights sink, the dedicated insights pool and partition maintenance on `Client`. See [Insights](#insights). |
| `WithInsightsEventsTable(string)` | `"insights_events"` | Insights events table name. Valid identifier, at most 40 characters (partition and index names must fit in 63). |
| `WithInsightsRetention(time.Duration)` | `30 days` | How long insights events are kept (day granularity, enforced by dropping partitions). Must be at least 24h. |
| `WithInsightsPoolMaxConnections(int32)` | `2` | Max connections of the insights pool (writer pool of `Client`, or the pool of `InsightsReader`). Must be at least 1. |
| `WithInsightsStatementTimeout(time.Duration)` | `5s` | `statement_timeout` of the insights writer pool. Must be greater than zero. |
| `WithInsightsReadStatementTimeout(time.Duration)` | `15s` | `statement_timeout` of the `InsightsReader` pool. Must be greater than zero. |
| `WithPoolMaxConnections(int32)` | pgx default | Max pool connections |
| `WithPoolMinConnections(int32)` | pgx default | Min pool connections |
| `WithPoolMinIdleConnections(int32)` | pgx default | Min idle connections |
| `WithPoolMaxConnectionLifetime(time.Duration)` | pgx default | Max connection lifetime |
| `WithPoolMaxConnectionLifetimeJitter(time.Duration)` | pgx default | Jitter added to max connection lifetime |
| `WithPoolMaxConnectionIdleTime(time.Duration)` | pgx default | Max connection idle time |
| `WithPoolHealthCheckPeriod(time.Duration)` | pgx default | Health check interval |

### SSL/TLS

```go
postgres.SSLModeDisable    // No SSL
postgres.SSLModeAllow      // Try non-SSL first, then SSL
postgres.SSLModePrefer     // Try SSL first, then non-SSL (default)
postgres.SSLModeRequire    // SSL only, no certificate verification
postgres.SSLModeVerifyCA   // SSL with CA certificate verification
postgres.SSLModeVerifyFull // SSL with CA and hostname verification
```

`sslmode` controls whether TLS is used and how strictly the server certificate is verified. Certificate files are additive — they provide the cryptographic material for the negotiated TLS connection.

**CA certificate** (`WithSSLRootCert`) — used to verify the server's certificate against a private CA. Only meaningful with `SSLModeVerifyCA` or `SSLModeVerifyFull`. When omitted, the system trust store is used.

**Client certificate + key** (`WithSSLCert` + `WithSSLKey`) — enables mutual TLS (mTLS). Both must be set together. Works with any SSL mode except `SSLModeDisable`.

Example — full mutual TLS with a private CA using certificate files:

```go
client := postgres.New(logger,
    postgres.WithUser("appuser"),
    postgres.WithDatabase("appdb"),
    postgres.WithSSLMode(postgres.SSLModeVerifyFull),
    postgres.WithSSLRootCert("/etc/ssl/certs/ca.crt"),
    postgres.WithSSLCert("/etc/ssl/certs/client.crt"),
    postgres.WithSSLKey("/etc/ssl/private/client.key"),
)
```

### Custom Table Names

Custom table names are useful for multi-tenant setups or running integration tests alongside production data:

```go
client := postgres.New(logger,
    postgres.WithUser("myuser"),
    postgres.WithDatabase("mydb"),
    postgres.WithIssuesTable("myapp_issues"),
    postgres.WithAlertsTable("myapp_alerts"),
    postgres.WithMoveMappingsTable("myapp_move_mappings"),
    postgres.WithChannelProcessingStateTable("myapp_channel_processing_state"),
)
```

Table names must be valid PostgreSQL unquoted identifiers (letters, digits, underscores; must not start with a digit).

## TTL (Time-To-Live)

TTL is always active. By default, alert records expire after **30 days** and closed issue records expire after **180 days**. Open issues never expire.

When a record's TTL expires it is immediately excluded from all read operations. A background goroutine (started by `Init`, stopped by `Close`) periodically runs a `DELETE` to physically remove expired rows. The cleanup interval defaults to 1 hour and is configurable via `WithTTLCleanupInterval`. The goroutine can be disabled entirely with `WithTTLCleanupDisabled` — expired rows will still be excluded from reads, but never physically deleted.

To override the defaults:

```go
client := postgres.New(logger,
    postgres.WithUser("myuser"),
    postgres.WithDatabase("mydb"),
    postgres.WithAlertsTimeToLive(7 * 24 * time.Hour),   // 7 days
    postgres.WithIssuesTimeToLive(90 * 24 * time.Hour),  // 90 days
    postgres.WithTTLCleanupInterval(15 * time.Minute),
)
```

## Database Schema

`Init` manages schema creation and evolution automatically using a migrations table. On startup it runs any migrations that have not yet been applied and records them in a `schema_migrations` table. Migrations are applied atomically under a PostgreSQL advisory lock, so it is safe to call `Init` concurrently from multiple instances.

Eight tables are created on first `Init`:

- **`issues`** — Slack issues with correlation IDs and open/closed state
- **`alerts`** — Alert records
- **`move_mappings`** — Issue move tracking between channels
- **`channel_processing_state`** — Per-channel processing state (timestamps, last activity, open issue count)
- **`insights_events`** — Insights events, range-partitioned by day on `occurred_at` (migration 4; migration 5 added the `client` column and the `(client, occurred_at)` index). Always created, but empty unless insights is enabled. Daily partitions are named `<table>_pYYYYMMDD`.
- **`insights_events_hourly`** and **`insights_events_hourly_state`** — Hourly event counts and the time range they cover (migration 6, see [Hourly counts](#hourly-counts)). Named after the events table.
- **`schema_migrations`** — Migration tracking (version + applied timestamp)

Migration 8 drops four indexes that the unique indexes (see [Behaviour](#behaviour)) made redundant: `<issues>_channel_correlation_idx`, `<issues>_channel_slack_post_idx`, `<issues>_is_open_idx` and `<move_mappings>_channel_correlation_idx`. This is instant, but briefly locks the tables.

All data tables include a `version` column for data-format versioning and an `attrs` JSONB column for flexible storage (nullable in `insights_events`). The `issues` and `alerts` tables additionally include an `expires_at` column used for TTL.

`DropAllData` also drops the insights tables and all partitions.

Use `WithSchemaMigrationsTable` to customise the migrations table name (useful when running multiple instances in the same database):

```go
client := postgres.New(logger,
    postgres.WithUser("myuser"),
    postgres.WithDatabase("mydb"),
    postgres.WithSchemaMigrationsTable("myapp_schema_migrations"),
)
```

## Behaviour

- **Uniqueness** — unique indexes allow one open issue per channel and correlation ID, one issue per channel and Slack post ID, and one move mapping per channel and correlation ID. Saving a duplicate fails. Issues without a Slack post ID are not subject to the second rule.
- **Batches** — `SaveIssues` is atomic: all issues are saved, or none.
- **Consistency** — a write is visible to all reads that start after it returns.
- **Moves** — `MoveIssue` saves the issue with its new channel ID. An issue that is not stored in the source channel is created in the target channel, so it is never lost.
- **JSON** — bodies are stored as JSONB, which does not keep key order or whitespace, and cannot store NUL characters (`types.Alert.Clean` removes them from alerts).
- **Timestamps** — the channel processing state is stored with microsecond precision, and its created time is never changed after the first save.
- **`skipSchemaValidation`** — the argument of `Init` is ignored. Migrations always run.

## Insights

Insights records structured events (alert outcomes, issue lifecycle, commands, Slack posts, ...) for dashboards and reporting. It is opt-in and isolated from the regular alert and issue storage.

### Writing events

```go
client := postgres.New(logger,
    postgres.WithUser("myuser"),
    postgres.WithDatabase("mydb"),
    postgres.WithInsightsEnabled(),
    postgres.WithInsightsRetention(30 * 24 * time.Hour),
)
```

With `WithInsightsEnabled`:

- `Connect` opens a second, small pool (default 2 connections) used only for insights, with `statement_timeout` (default 5s), `lock_timeout=1s`, `synchronous_commit=off`, `plan_cache_mode=force_custom_plan` and `application_name=slackmgr-insights`. The main pool is never used for insights.
- `InsightsSink()` returns a `storage.InsightsSink` (the client implements `storage.InsightsSinkProvider`). `WriteInsightsEvents` writes a batch with a single `COPY`, outside any issue or alert transaction. Events are best-effort: an error loses the batch.
- `InsightsReader()` returns a `storage.InsightsReader` over the insights pool (the client implements `storage.InsightsReaderProvider`). Both return `nil` when insights is disabled.

Without `WithInsightsEnabled` the client opens no extra pool, and both providers return `nil`.

### Partitions and retention

The events table is partitioned by day (UTC). There is no default partition, so a missing partition makes the `COPY` fail (the batch is lost) — the maintenance below prevents that.

When insights is enabled, `Init` runs partition maintenance once, then a background goroutine repeats it hourly until `Close`. Maintenance errors are logged and never fail `Init`. Each step runs in its own transaction on the insights pool, under a `pg_try_advisory_xact_lock`, so only one instance at a time does the work (others skip), with `lock_timeout = 2s`:

1. **Create** the partitions for yesterday through today + 3 days (`CREATE TABLE IF NOT EXISTS <table>_pYYYYMMDD PARTITION OF <table> ...`).
2. **Drop** partitions whose whole day is older than the retention (`WithInsightsRetention`, default 30 days, minimum 24h). Only tables named `<table>_pYYYYMMDD` are considered. Dropping a partition is O(1) and creates no bloat. If a long-running reader blocks the drop, it is retried an hour later.

The same goroutine also builds missing partition indexes and updates the hourly counts, first one minute after `Init` and then every 5 minutes (see [Indexes](#indexes) and [Hourly counts](#hourly-counts)).

Creating a partition for a new day briefly takes an `ACCESS EXCLUSIVE` lock on the parent table (once per day, because partitions are pre-created). Existing partitions take no lock.

The writer user must own the events table (it runs the DDL). Because retention is day-granular, up to one extra day of events can remain beyond the configured retention.

### Event storage (`attrs`)

Frequently filtered fields are columns (`type`, `reason`, `channel_id`, `related_channel_id`, `issue_id`, `correlation_id`, `severity`, `route_key`, `actor_id`, `client`). The rest is stored in the nullable `attrs` JSONB column, with the keys `prevSeverity`, `alertType`, `host`, `author`, `actorName`, `count`, `detail` and `values` (an object of numbers). `attrs` is `NULL` when all of them are empty. The row `version` is `InsightsEventModelVersion`.

Events contain some personal data: `actor_id` and `actorName` (the Slack user ID and real name of users who run commands), the alert `host` and `author`, and the `client` (it falls back to the alert `username`, which some integrations set to a person's name). They are kept for the insights retention (`WithInsightsRetention`, default 30 days).

### Indexes

The events table has these indexes (each partition gets its own copy):

- `(channel_id, type, occurred_at)` — queries for channels, and the latest events of a channel
- `(type, occurred_at) INCLUDE (issue_id)` — queries for event types across all channels, and index-only distinct issue counts (migration 6)
- `(type, occurred_at) INCLUDE (issue_id, channel_id, correlation_id, route_key, client, reason)`, only for the low-volume issue lifecycle events (`issue.created`, `issue.resolved`, `issue.reopened`, `issue.archived`, `issue.escalated`, `issue.moved`) — index-only counts of them, e.g. new issues by route key, or reopens by issue (migration 7). These events are spread thinly over the table, so reading them from the table costs about one page per event. Every included column has a bounded length, so an index entry stays below the btree size limit; `attrs` is not included for that reason, so value stats (e.g. issue lifecycle durations) still read the table
- `(client, occurred_at)`, `(issue_id, occurred_at)` and a BRIN index on `occurred_at`

Migrations 6 and 7 create their indexes on the parent table only (`CREATE INDEX ... ON ONLY`), which is instant and locks no partition. Partitions created afterwards get them automatically. The maintenance goroutine builds them on the existing partitions one at a time, each in its own short transaction, and attaches them to the parent index (which becomes valid when all partitions have it). Only the partition being indexed is locked against writes, and only today's partition gets writes, so insights writes are delayed at most for the time it takes to index today's events. If today's partition is busy (`lock_timeout`), it is retried in the next run.

### Hourly counts

Dashboards often count events over long time ranges (e.g. 30 days), which reads every event when done on the events table. The writer client therefore keeps hourly counts by event type, reason, channel and client in `<table>_hourly`, and the time range they cover in `<table>_hourly_state`.

Every 5 minutes, the maintenance goroutine counts every complete hour that ended at least 5 minutes ago, in chunks of 6 hours, each in its own transaction. Each run also counts the last 2 covered hours again, so events written late (e.g. after write retries) are included. The first run after migration 6 counts the existing events (the whole retention), spread over several runs if needed (each run stops starting new chunks after 30 seconds). Counts older than the retention are deleted.

The readers use them automatically for count queries (`CountInsightsEvents` without `Distinct`) that group and filter only by time bucket (whole hours), type, reason, channel and client: complete hours in the covered range are read from the hourly counts, the rest of the time range from the events. The result is the same as counting the events, except for events written more than 2 hours after they occurred, which only the events table includes. Other queries (other dimensions or filters, distinct counts, value stats and event lists) always read the events.

A reader reads the covered range at most once a minute. If the tables do not exist yet (schema older than version 6), the reader may not read them, or no counts have been computed yet, it counts the events instead (and logs once at info level if the tables are not readable).

### Read-only access

Dashboards and other read-only consumers should use `InsightsReader`, not `Client`. **Do not call `Client.Init` with a read-only user**: it runs DDL (`CREATE TABLE IF NOT EXISTS ...`) and fails.

```go
reader := postgres.NewInsightsReader(logger,
    postgres.WithHost("db"),
    postgres.WithUser("insights_reader"),
    postgres.WithPassword("..."),
    postgres.WithDatabase("mydb"),
)

if err := reader.Connect(ctx); err != nil {
    log.Fatal(err)
}
defer reader.Close()

if err := reader.CheckSchema(ctx); err != nil {
    log.Fatal(err) // schema not initialised by a privileged user
}

rows, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{...})
```

`NewInsightsReader` accepts the same options as `New`; the connection options, table names (`WithIssuesTable`, `WithSchemaMigrationsTable`, `WithInsightsEventsTable`), `WithInsightsPoolMaxConnections` and `WithInsightsReadStatementTimeout` (default 15s) are used. It:

- opens a single pool with `default_transaction_read_only=on` (writes are rejected by the server) and `plan_cache_mode=force_custom_plan` (see [Queries](#queries)),
- never runs migrations or DDL and never starts goroutines,
- provides `CheckSchema`, which reads `MAX(version)` from the migrations table and fails if it is below 5 ("run Init with a privileged user first"). Version 5 added the `client` column that the reader queries, so upgrade the writer (which runs the migrations in `Init`) before the reader.

Required grants (the partitions are read through the parent table, so new partitions need **no** additional grants; this is verified by the integration tests):

```sql
GRANT SELECT ON issues, insights_events, insights_events_hourly, insights_events_hourly_state, schema_migrations TO insights_reader;
```

(Use your configured table names.) `issues` is needed by `LoadOpenIssues`, `schema_migrations` by `CheckSchema`, and the hourly tables by count queries over the hourly counts (without them, counts read the events, which is slower). The grants are table-level, so columns added by later migrations (such as `client` in migration 5) need no additional grants.

Migration 6 grants `SELECT` on the hourly tables to every role that has `SELECT` on the events table at the time it runs, so an existing reader needs no new grant. Roles granted access later need the full grant above.

### Migration 5 (`client` column)

Migration 5 runs `ALTER TABLE <table> ADD COLUMN IF NOT EXISTS client TEXT NOT NULL DEFAULT ''` and `CREATE INDEX IF NOT EXISTS <table>_client_time_idx ON <table> (client, occurred_at)` on the partitioned parent table. PostgreSQL applies both to all existing partitions, and to partitions created later. Adding the column is a metadata-only change (no table rewrite); events recorded before the migration have an empty `client`. Building the index on existing partitions blocks inserts into the events table while it runs (insights writes may fail and lose their batch, alert processing is not affected); the time depends on the amount of retained events.

### Migration 6 (type index and hourly counts)

Migration 6 creates the type index on the events table (parent only, see [Indexes](#indexes)), the hourly count tables with their indexes, and grants `SELECT` on them to the roles that can read the events table. It takes no lock on the partitions and does not block insights writes. The maintenance goroutine then builds the partition indexes and counts the existing events, starting one minute after `Init`.

### Migration 7 (issue index)

Migration 7 creates the covering index of the issue lifecycle events on the parent table only (see [Indexes](#indexes)). It takes no lock on the partitions; the maintenance goroutine builds it on the existing partitions.

### Queries

The insights pools (the writer client's and the reader's) set `plan_cache_mode=force_custom_plan`. Event types are bind parameters, and only a plan made with their values can use the partial issue index; a generic cached plan would read the table instead. Planning costs a few milliseconds per query.

A filter list with one value is compared with `=` (rather than `= ANY`), so that the planner can use an ordered index scan. Distinct counts deduplicate with a hash aggregate before counting.

Count and stats queries fetch one row more than the limit. Without an explicit `Limit`, a query matching more than `storage.MaxInsightsRows` groups fails with `storage.ErrInsightsTooManyRows`; with one, the extra rows are dropped.

Queries use whitelisted SQL expressions only; all values, including the value key and bucket size, are bind parameters. Every query is validated with its `Validate` method first.

## Development

`make test` runs the unit tests. The integration tests, which cover the whole `manager.DB` implementation and the insights queries, need a local PostgreSQL. From the root of the repository:

```bash
docker compose up -d
make test-integration
```

They use their own tables (`__*_integration_test`) and also run in CI.

## License

This project is licensed under the MIT License — see the [LICENSE](../LICENSE) file for details.

Copyright (c) 2026 Peter Aglen
