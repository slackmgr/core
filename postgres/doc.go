// Package postgres is the PostgreSQL database of the Slack Manager. [Client]
// implements [github.com/slackmgr/core/manager.DB].
//
// It uses pgx v5 with connection pooling (pgxpool) and stores all entities
// as JSONB with indexed columns for efficient querying.
//
// # Usage
//
// Create a client using [New] with functional options, call [Client.Connect]
// to establish the connection pool, and then [Client.Init] to create the
// database schema:
//
//	client := postgres.New(logger,
//	    postgres.WithHost("localhost"),
//	    postgres.WithPort(5432),
//	    postgres.WithUser("postgres"),
//	    postgres.WithPassword("secret"),
//	    postgres.WithDatabase("slack_manager"),
//	)
//
//	if err := client.Connect(ctx); err != nil {
//	    log.Fatal(err)
//	}
//	defer client.Close(ctx)
//
//	if err := client.Init(ctx, false); err != nil {
//	    log.Fatal(err)
//	}
//
// # Database Tables
//
// Eight tables are created automatically by [Client.Init] (table names are
// configurable via the corresponding With* options):
//
//   - issues — Slack issues with correlation IDs, open/closed state, and TTL
//   - alerts — Alert records with TTL
//   - move_mappings — Issue move tracking between channels
//   - channel_processing_state — Per-channel processing timestamps
//   - schema_migrations — Applied schema migrations
//   - insights_events — Insights events, partitioned by day (see Insights)
//   - insights_events_hourly, insights_events_hourly_state — Hourly event
//     counts and the time range they cover (see Insights)
//
// Issues, alerts and move mappings are stored as JSON in an attrs JSONB column.
// JSONB does not keep the key order or whitespace of the original JSON, and
// cannot store NUL characters (U+0000).
//
// Unique indexes ensure that a channel has at most one open issue per
// correlation ID, one issue per Slack post ID, and one move mapping per
// correlation ID. Saving a duplicate fails.
//
// # Connection Pool
//
// The underlying pgxpool can be tuned with the pool-specific options:
// [WithPoolMaxConnections], [WithPoolMinConnections],
// [WithPoolMinIdleConnections], [WithPoolMaxConnectionLifetime],
// [WithPoolMaxConnectionIdleTime], [WithPoolHealthCheckPeriod], and
// [WithPoolMaxConnectionLifetimeJitter].
//
// # TTL and Cleanup
//
// Closed issues and alerts are assigned an expiry timestamp on write.
// Default TTLs are 180 days for issues and 30 days for alerts; both are
// configurable via [WithIssuesTimeToLive] and [WithAlertsTimeToLive].
//
// A background goroutine periodically deletes expired rows. Its interval
// defaults to 1 hour and can be changed with [WithTTLCleanupInterval] or
// disabled entirely with [WithTTLCleanupDisabled].
//
// # Insights
//
// With [WithInsightsEnabled] the [Client] implements [storage.InsightsSinkProvider]
// and [storage.InsightsReaderProvider], using a dedicated connection pool and
// daily partitions that are created and dropped automatically (see
// [WithInsightsRetention]). The client also keeps hourly event counts, which
// readers use for count queries over long time ranges. Read-only consumers use
// [NewInsightsReader], which needs only SELECT privileges and never runs DDL.
//
// # Schema Migrations
//
// [Client.Init] runs the schema migrations that are not yet applied, each in
// its own transaction, and records them in the migrations table. The
// skipSchemaValidation argument is ignored.
//
// # Statement Timeout
//
// Statements on the main connection pool are cancelled by the server after 30
// seconds. This can be changed or disabled with [WithStatementTimeout]. Schema
// migrations are not limited by it.
//
// # SSL
//
// SSL behaviour is controlled by [WithSSLMode] using the [SSLMode] constants
// ([SSLModeDisable], [SSLModeAllow], [SSLModePrefer], [SSLModeRequire],
// [SSLModeVerifyCA], [SSLModeVerifyFull]). The default is [SSLModePrefer].
package postgres
