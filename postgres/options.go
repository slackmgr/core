package postgres

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/slackmgr/core/storage"
)

// validIdentifier matches valid PostgreSQL unquoted identifiers.
// Must start with letter or underscore, followed by letters, digits, or underscores.
var validIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

const (
	// IssueModelVersion is the value stored in the version column of every issue row.
	IssueModelVersion = 2

	// AlertModelVersion is the value stored in the version column of every alert row.
	AlertModelVersion = 2

	// MoveMappingModelVersion is the value stored in the version column of every move mapping row.
	MoveMappingModelVersion = 2

	// ChannelProcessingStateModelVersion is the value stored in the version column of every channel processing state row.
	ChannelProcessingStateModelVersion = 2

	// InsightsEventModelVersion is the value stored in the version column of every insights event row.
	InsightsEventModelVersion = 1
)

const (
	// maxInsightsTableNameLen is the maximum length of the insights events table name. Partition names
	// (<table>_pYYYYMMDD) and index names must fit in PostgreSQL's 63 character identifier limit.
	maxInsightsTableNameLen = 40

	// minInsightsRetention is the minimum insights retention. Retention has day granularity.
	minInsightsRetention = 24 * time.Hour
)

// SSLMode represents PostgreSQL SSL connection modes.
type SSLMode string

// The supported SSL modes. See [WithSSLMode].
const (
	SSLModeDisable    SSLMode = "disable"     // No SSL
	SSLModeAllow      SSLMode = "allow"       // Try non-SSL first, then SSL
	SSLModePrefer     SSLMode = "prefer"      // Try SSL first, then non-SSL (default)
	SSLModeRequire    SSLMode = "require"     // Only SSL (no certificate verification)
	SSLModeVerifyCA   SSLMode = "verify-ca"   // SSL with CA verification
	SSLModeVerifyFull SSLMode = "verify-full" // SSL with CA and hostname verification
)

// Option is a functional option for configuring a [Client] or an [InsightsReader].
type Option func(*options)

type options struct {
	host                            string
	port                            int
	user                            string
	password                        string
	database                        string
	sslMode                         SSLMode
	sslRootCert                     string
	sslCert                         string
	sslKey                          string
	poolMaxConnections              *int32
	poolMinConnections              *int32
	poolMinIdleConnections          *int32
	poolMaxConnectionLifetime       *time.Duration
	poolMaxConnectionIdleTime       *time.Duration
	poolHealthCheckPeriod           *time.Duration
	poolMaxConnectionLifetimeJitter *time.Duration
	issuesTable                     string
	alertsTable                     string
	moveMappingsTable               string
	channelProcessingStateTable     string
	schemaMigrationsTable           string
	statementTimeout                time.Duration // statement_timeout of the main pool, zero means the server default
	alertsTimeToLive                time.Duration
	issuesTimeToLive                time.Duration
	ttlCleanupInterval              *time.Duration
	ttlCleanupBatchSize             int
	ttlCleanupBatchPause            time.Duration
	insightsEnabled                 bool
	insightsEventsTable             string
	insightsRetention               time.Duration
	insightsPoolMaxConnections      int32
	insightsStatementTimeout        time.Duration
	insightsReadStatementTimeout    time.Duration
	insightsRollupFirstDelay        time.Duration    // delay of the first rollup and index run after Init
	insightsRollupInterval          time.Duration    // interval of the rollup and index runs
	nowFn                           func() time.Time // test hook, defaults to time.Now
}

// now returns the current time, using the injectable clock if set.
func (o *options) now() time.Time {
	if o.nowFn != nil {
		return o.nowFn()
	}

	return time.Now()
}

func newOptions() *options {
	defaultCleanupInterval := time.Hour

	return &options{
		host:                        "localhost",
		port:                        5432,
		sslMode:                     SSLModePrefer,
		issuesTable:                 "issues",
		alertsTable:                 "alerts",
		moveMappingsTable:           "move_mappings",
		channelProcessingStateTable: "channel_processing_state",
		schemaMigrationsTable:       "schema_migrations",
		statementTimeout:            30 * time.Second,
		alertsTimeToLive:            30 * 24 * time.Hour,
		issuesTimeToLive:            180 * 24 * time.Hour,
		ttlCleanupInterval:          &defaultCleanupInterval,
		ttlCleanupBatchSize:         5000,
		ttlCleanupBatchPause:        defaultTTLCleanupBatchPause,

		insightsEventsTable:          "insights_events",
		insightsRetention:            30 * 24 * time.Hour,
		insightsPoolMaxConnections:   2,
		insightsStatementTimeout:     5 * time.Second,
		insightsReadStatementTimeout: 15 * time.Second,
		insightsRollupFirstDelay:     insightsRollupFirstDelay,
		insightsRollupInterval:       insightsRollupInterval,
	}
}

// insightsHourlyTable returns the name of the table with the hourly event counts (rollups).
func (o *options) insightsHourlyTable() string {
	return o.insightsEventsTable + "_hourly"
}

// insightsHourlyStateTable returns the name of the table with the time range that the hourly counts cover.
func (o *options) insightsHourlyStateTable() string {
	return o.insightsEventsTable + "_hourly_state"
}

// insightsTypeIndex returns the name of the (type, occurred_at) index on the partitioned insights events table.
func (o *options) insightsTypeIndex() string {
	return o.insightsEventsTable + "_type_time_idx"
}

// insightsIssueIndex returns the name of the covering index of the issue lifecycle events (see
// [insightsIssueIndexTypes]) on the partitioned insights events table.
func (o *options) insightsIssueIndex() string {
	return o.insightsEventsTable + "_issue_events_idx"
}

// insightsPartitionIndex is an index of the partitioned insights events table that the maintenance goroutine builds
// on the partitions that existed before the migration that added it (see ensureInsightsPartitionIndexes).
type insightsPartitionIndex struct {
	parent     string // name of the index on the parent table
	suffix     string // suffix of the partition index name (<partition>_<suffix>)
	definition string // columns and predicate, after "ON <partition>"
}

// insightsIssueIndexTypes are the low-volume issue lifecycle event types covered by the issue index. issue.updated
// is excluded: it is recorded for every alert of an issue.
func insightsIssueIndexTypes() []storage.InsightsEventType {
	return []storage.InsightsEventType{
		storage.InsightsEventIssueCreated, storage.InsightsEventIssueResolved, storage.InsightsEventIssueReopened,
		storage.InsightsEventIssueArchived, storage.InsightsEventIssueEscalated, storage.InsightsEventIssueMoved,
	}
}

// insightsPartitionIndexes returns the indexes built per partition, in build order.
func (o *options) insightsPartitionIndexes() []insightsPartitionIndex {
	quoted := make([]string, 0, len(insightsIssueIndexTypes()))
	for _, t := range insightsIssueIndexTypes() {
		quoted = append(quoted, "'"+string(t)+"'") // Constants without quotes, safe to interpolate
	}

	return []insightsPartitionIndex{
		{parent: o.insightsTypeIndex(), suffix: "type_idx", definition: "(type, occurred_at) INCLUDE (issue_id)"},
		{
			parent: o.insightsIssueIndex(), suffix: "issue_idx",
			definition: "(type, occurred_at) INCLUDE (issue_id, channel_id, correlation_id, route_key, client, reason) WHERE type IN (" + strings.Join(quoted, ", ") + ")",
		},
	}
}

// WithHost sets the database host. Defaults to "localhost".
func WithHost(host string) Option {
	return func(o *options) { o.host = host }
}

// WithPort sets the database port. Defaults to 5432.
func WithPort(port int) Option {
	return func(o *options) { o.port = port }
}

// WithUser sets the database user. It is required.
func WithUser(user string) Option {
	return func(o *options) { o.user = user }
}

// WithPassword sets the database password. Defaults to no password.
func WithPassword(password string) Option {
	return func(o *options) { o.password = password }
}

// WithDatabase sets the database name. It is required.
func WithDatabase(database string) Option {
	return func(o *options) { o.database = database }
}

// WithSSLMode sets the SSL mode of the connections. Defaults to [SSLModePrefer].
func WithSSLMode(mode SSLMode) Option {
	return func(o *options) { o.sslMode = mode }
}

// WithSSLRootCert sets the path to the CA certificate file used to verify the
// server's certificate. Useful when using SSLModeVerifyCA or SSLModeVerifyFull
// against a private CA that is not in the system trust store.
func WithSSLRootCert(path string) Option {
	return func(o *options) { o.sslRootCert = path }
}

// WithSSLCert sets the path to the client certificate file for mutual TLS
// authentication. Must be used together with WithSSLKey.
func WithSSLCert(path string) Option {
	return func(o *options) { o.sslCert = path }
}

// WithSSLKey sets the path to the client private key file for mutual TLS
// authentication. Must be used together with WithSSLCert.
func WithSSLKey(path string) Option {
	return func(o *options) { o.sslKey = path }
}

// WithPoolMaxConnections sets the maximum number of connections in the main pool. Defaults to the pgx default.
func WithPoolMaxConnections(n int32) Option {
	return func(o *options) { o.poolMaxConnections = &n }
}

// WithPoolMinConnections sets the minimum number of connections in the main pool. Defaults to the pgx default.
func WithPoolMinConnections(n int32) Option {
	return func(o *options) { o.poolMinConnections = &n }
}

// WithPoolMinIdleConnections sets the minimum number of idle connections in the main pool. Defaults to the pgx default.
func WithPoolMinIdleConnections(n int32) Option {
	return func(o *options) { o.poolMinIdleConnections = &n }
}

// WithPoolMaxConnectionLifetime sets how long a connection in the main pool is used before it is replaced. Defaults to
// the pgx default.
func WithPoolMaxConnectionLifetime(d time.Duration) Option {
	return func(o *options) { o.poolMaxConnectionLifetime = &d }
}

// WithPoolMaxConnectionIdleTime sets how long a connection in the main pool can be idle before it is closed. Defaults to
// the pgx default.
func WithPoolMaxConnectionIdleTime(d time.Duration) Option {
	return func(o *options) { o.poolMaxConnectionIdleTime = &d }
}

// WithPoolHealthCheckPeriod sets the interval between health checks of idle connections in the main pool. Defaults to the
// pgx default.
func WithPoolHealthCheckPeriod(d time.Duration) Option {
	return func(o *options) { o.poolHealthCheckPeriod = &d }
}

// WithPoolMaxConnectionLifetimeJitter sets the maximum random time added to the connection lifetime (see
// [WithPoolMaxConnectionLifetime]), so that connections are not all replaced at once. Defaults to the pgx default.
func WithPoolMaxConnectionLifetimeJitter(d time.Duration) Option {
	return func(o *options) { o.poolMaxConnectionLifetimeJitter = &d }
}

// WithIssuesTable sets the name of the issues table. Defaults to "issues".
func WithIssuesTable(name string) Option {
	return func(o *options) { o.issuesTable = name }
}

// WithAlertsTable sets the name of the alerts table. Defaults to "alerts".
func WithAlertsTable(name string) Option {
	return func(o *options) { o.alertsTable = name }
}

// WithMoveMappingsTable sets the name of the move mappings table. Defaults to "move_mappings".
func WithMoveMappingsTable(name string) Option {
	return func(o *options) { o.moveMappingsTable = name }
}

// WithChannelProcessingStateTable sets the name of the channel processing state table. Defaults to
// "channel_processing_state".
func WithChannelProcessingStateTable(name string) Option {
	return func(o *options) { o.channelProcessingStateTable = name }
}

// WithSchemaMigrationsTable sets the name of the table used to track applied
// schema migrations. Defaults to "schema_migrations".
func WithSchemaMigrationsTable(name string) Option {
	return func(o *options) { o.schemaMigrationsTable = name }
}

// WithStatementTimeout sets the statement_timeout of the main pool, i.e. how long the server runs a statement before it
// is cancelled. Defaults to 30 seconds. Zero leaves the timeout at the server default. The duration cannot be negative.
//
// Schema migrations are not limited by it. The insights pools have their own timeouts (see
// [WithInsightsStatementTimeout] and [WithInsightsReadStatementTimeout]).
func WithStatementTimeout(d time.Duration) Option {
	return func(o *options) { o.statementTimeout = d }
}

// WithAlertsTimeToLive sets the TTL applied to alert records. The default is
// 30 days. The duration must be greater than zero.
func WithAlertsTimeToLive(d time.Duration) Option {
	return func(o *options) { o.alertsTimeToLive = d }
}

// WithIssuesTimeToLive sets the TTL applied to closed issue records. The
// default is 180 days. The duration must be greater than zero.
func WithIssuesTimeToLive(d time.Duration) Option {
	return func(o *options) { o.issuesTimeToLive = d }
}

// WithTTLCleanupInterval sets how often the background goroutine runs to
// physically delete expired rows. Defaults to 1 hour. The duration must be
// greater than zero.
func WithTTLCleanupInterval(d time.Duration) Option {
	return func(o *options) { o.ttlCleanupInterval = &d }
}

// WithTTLCleanupDisabled disables the background TTL cleanup goroutine.
// When disabled, expired rows are excluded from reads but never physically
// deleted. Useful in tests or environments that handle cleanup externally.
func WithTTLCleanupDisabled() Option {
	return func(o *options) { o.ttlCleanupInterval = nil }
}

// WithTTLCleanupBatchSize sets the maximum number of expired rows deleted per
// statement by the background TTL cleanup. Expired rows are deleted in batches of
// this size, each in its own short transaction, until none remain. Defaults to
// 5000. The value must be greater than zero.
func WithTTLCleanupBatchSize(n int) Option {
	return func(o *options) { o.ttlCleanupBatchSize = n }
}

// WithInsightsEnabled enables recording of insights events. It is opt-in: when set, [Client.Connect] opens a
// second, small connection pool dedicated to insights, [Client.InsightsSink] and [Client.InsightsReader] return
// non-nil values, and [Client.Init] creates and drops daily partitions of the insights events table (once on
// Init, then hourly until [Client.Close]) and starts updating the hourly event counts that readers use for count
// queries (every 5 minutes). The insights tables themselves are always created by the schema migrations.
func WithInsightsEnabled() Option {
	return func(o *options) { o.insightsEnabled = true }
}

// WithInsightsEventsTable sets the name of the partitioned insights events table. Defaults to "insights_events".
// The name must be a valid identifier of at most 40 characters, so that partition and index names fit in
// PostgreSQL's 63 character limit.
func WithInsightsEventsTable(name string) Option {
	return func(o *options) { o.insightsEventsTable = name }
}

// WithInsightsRetention sets how long insights events are kept. Retention is enforced by dropping whole daily
// partitions, so it has day granularity: a partition is dropped when its whole day is older than the retention.
// Defaults to 30 days. The duration must be at least 24 hours.
func WithInsightsRetention(d time.Duration) Option {
	return func(o *options) { o.insightsRetention = d }
}

// WithInsightsPoolMaxConnections sets the maximum number of connections in the insights pool (the writer pool of
// [Client], or the pool of [InsightsReader]). Defaults to 2. The value must be at least 1.
func WithInsightsPoolMaxConnections(n int32) Option {
	return func(o *options) { o.insightsPoolMaxConnections = n }
}

// WithInsightsStatementTimeout sets the server-side statement_timeout of the insights writer pool of [Client].
// Defaults to 5 seconds. The duration must be greater than zero.
func WithInsightsStatementTimeout(d time.Duration) Option {
	return func(o *options) { o.insightsStatementTimeout = d }
}

// WithInsightsReadStatementTimeout sets the server-side statement_timeout of the pool used by [InsightsReader].
// Defaults to 15 seconds. The duration must be greater than zero.
func WithInsightsReadStatementTimeout(d time.Duration) Option {
	return func(o *options) { o.insightsReadStatementTimeout = d }
}

// migration holds a versioned set of SQL statements that are applied once and
// recorded in the schema_migrations table.
type migration struct {
	version int
	stmts   []string
}

func (o *options) validate() error {
	if o.port < 1 || o.port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535, got %d", o.port)
	}

	if o.user == "" {
		return errors.New("user is required")
	}

	if o.database == "" {
		return errors.New("database is required")
	}

	if !o.sslMode.isValid() {
		return fmt.Errorf("invalid SSL mode: %s", o.sslMode)
	}

	if (o.sslCert == "") != (o.sslKey == "") {
		return errors.New("sslcert and sslkey must both be set or both be empty")
	}

	if err := validateTableName(o.issuesTable); err != nil {
		return fmt.Errorf("invalid issues table name: %w", err)
	}

	if err := validateTableName(o.alertsTable); err != nil {
		return fmt.Errorf("invalid alerts table name: %w", err)
	}

	if err := validateTableName(o.moveMappingsTable); err != nil {
		return fmt.Errorf("invalid move mappings table name: %w", err)
	}

	if err := validateTableName(o.channelProcessingStateTable); err != nil {
		return fmt.Errorf("invalid channel processing state table name: %w", err)
	}

	if err := validateTableName(o.schemaMigrationsTable); err != nil {
		return fmt.Errorf("invalid schema migrations table name: %w", err)
	}

	if err := validateTableName(o.insightsEventsTable); err != nil {
		return fmt.Errorf("invalid insights events table name: %w", err)
	}

	if len(o.insightsEventsTable) > maxInsightsTableNameLen {
		return fmt.Errorf("insights events table name %q is too long: %d characters (max %d)", o.insightsEventsTable, len(o.insightsEventsTable), maxInsightsTableNameLen)
	}

	if o.insightsRetention < minInsightsRetention {
		return fmt.Errorf("insights retention must be at least %s", minInsightsRetention)
	}

	if o.insightsPoolMaxConnections < 1 {
		return errors.New("insights pool max connections must be at least 1")
	}

	if o.insightsStatementTimeout <= 0 {
		return errors.New("insights statement timeout must be greater than zero")
	}

	if o.insightsReadStatementTimeout <= 0 {
		return errors.New("insights read statement timeout must be greater than zero")
	}

	// A shorter timeout would be rounded down to zero milliseconds, which disables it.
	if o.statementTimeout != 0 && o.statementTimeout < time.Millisecond {
		return errors.New("statement timeout must be zero (server default) or at least one millisecond")
	}

	if o.alertsTimeToLive <= 0 {
		return errors.New("alerts time to live must be greater than zero")
	}

	if o.issuesTimeToLive <= 0 {
		return errors.New("issues time to live must be greater than zero")
	}

	if o.ttlCleanupInterval != nil && *o.ttlCleanupInterval <= 0 {
		return errors.New("TTL cleanup interval must be positive")
	}

	if o.ttlCleanupBatchSize <= 0 {
		return errors.New("TTL cleanup batch size must be greater than zero")
	}

	return nil
}

func validateTableName(name string) error {
	if !validIdentifier.MatchString(name) {
		return fmt.Errorf("table name %q contains invalid characters", name)
	}

	return nil
}

// isValid returns true if the SSL mode is a valid PostgreSQL SSL mode.
func (s SSLMode) isValid() bool {
	switch s {
	case SSLModeDisable, SSLModeAllow, SSLModePrefer, SSLModeRequire, SSLModeVerifyCA, SSLModeVerifyFull:
		return true
	default:
		return false
	}
}

func (o *options) connectionString() string {
	host := net.JoinHostPort(o.host, strconv.Itoa(o.port))

	userInfo := url.User(o.user)

	if o.password != "" {
		userInfo = url.UserPassword(o.user, o.password)
	}

	dsn := fmt.Sprintf("postgres://%s@%s/%s?sslmode=%s", userInfo, host, url.PathEscape(o.database), o.sslMode)

	if o.sslRootCert != "" {
		dsn += "&sslrootcert=" + url.QueryEscape(o.sslRootCert)
	}

	if o.sslCert != "" {
		dsn += "&sslcert=" + url.QueryEscape(o.sslCert)
	}

	if o.sslKey != "" {
		dsn += "&sslkey=" + url.QueryEscape(o.sslKey)
	}

	return dsn
}

// migrations returns the ordered list of schema migrations. Each migration is
// applied exactly once and recorded in the schema_migrations table. To add a
// new migration, append an entry with the next version number.
func (o *options) migrations() []migration {
	return []migration{
		{
			version: 1,
			stmts: []string{
				// Issues table and indexes
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id text PRIMARY KEY, version SMALLINT NOT NULL, channel_id text NOT NULL, correlation_id text NOT NULL, is_open boolean NOT NULL, slack_post_id text NULL, attrs JSONB NOT NULL, expires_at TIMESTAMP WITH TIME ZONE NULL);`, o.issuesTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_channel_correlation_idx ON %s (channel_id, correlation_id);`, o.issuesTable, o.issuesTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_channel_slack_post_idx ON %s (channel_id, slack_post_id);`, o.issuesTable, o.issuesTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_is_open_idx ON %s (is_open) WHERE is_open = true;`, o.issuesTable, o.issuesTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_expires_at_idx ON %s (expires_at) WHERE expires_at IS NOT NULL;`, o.issuesTable, o.issuesTable),
				// Alerts table and index
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id text PRIMARY KEY, version SMALLINT NOT NULL, attrs JSONB NOT NULL, expires_at TIMESTAMP WITH TIME ZONE NULL);`, o.alertsTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_expires_at_idx ON %s (expires_at) WHERE expires_at IS NOT NULL;`, o.alertsTable, o.alertsTable),
				// Move mappings table and indexes
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id text PRIMARY KEY, version SMALLINT NOT NULL, channel_id text NOT NULL, correlation_id text NOT NULL, attrs JSONB NOT NULL);`, o.moveMappingsTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_channel_correlation_idx ON %s (channel_id, correlation_id);`, o.moveMappingsTable, o.moveMappingsTable),
				// Channel processing state table
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id text PRIMARY KEY, version SMALLINT NOT NULL, channel_id text NOT NULL, created TIMESTAMP WITH TIME ZONE NOT NULL, last_processed TIMESTAMP WITH TIME ZONE NOT NULL);`, o.channelProcessingStateTable),
			},
		},
		{
			version: 2,
			stmts: []string{
				// Enforce at most one open issue per (channel_id, correlation_id)
				fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s_open_channel_correlation_uniq ON %s (channel_id, correlation_id) WHERE is_open = true;`, o.issuesTable, o.issuesTable),
				// Enforce at most one issue per (channel_id, slack_post_id), NULLs excluded
				fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s_channel_slack_post_uniq ON %s (channel_id, slack_post_id) WHERE slack_post_id IS NOT NULL;`, o.issuesTable, o.issuesTable),
				// Enforce at most one move mapping per (channel_id, correlation_id)
				fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s_channel_correlation_uniq ON %s (channel_id, correlation_id);`, o.moveMappingsTable, o.moveMappingsTable),
			},
		},
		{
			version: 3,
			stmts: []string{
				// Persist the full channel processing state (previously only created and last_processed were stored)
				fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS last_channel_activity TIMESTAMP WITH TIME ZONE NULL;`, o.channelProcessingStateTable),
				fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS open_issues INTEGER NOT NULL DEFAULT 0;`, o.channelProcessingStateTable),
			},
		},
		{
			version: 4,
			stmts: []string{
				// Insights events table, partitioned by day on occurred_at. Always created (even when insights is
				// disabled) so that the migration sequence stays linear. Partitions are managed by the writer client.
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id BIGINT GENERATED ALWAYS AS IDENTITY, version SMALLINT NOT NULL, occurred_at TIMESTAMPTZ NOT NULL, type TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', channel_id TEXT NOT NULL DEFAULT '', related_channel_id TEXT NOT NULL DEFAULT '', issue_id TEXT NOT NULL DEFAULT '', correlation_id TEXT NOT NULL DEFAULT '', severity TEXT NOT NULL DEFAULT '', route_key TEXT NOT NULL DEFAULT '', actor_id TEXT NOT NULL DEFAULT '', attrs JSONB NULL) PARTITION BY RANGE (occurred_at);`, o.insightsEventsTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_time_brin ON %s USING BRIN (occurred_at);`, o.insightsEventsTable, o.insightsEventsTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_chan_type_time_idx ON %s (channel_id, type, occurred_at);`, o.insightsEventsTable, o.insightsEventsTable),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_issue_time_idx ON %s (issue_id, occurred_at) WHERE issue_id <> '';`, o.insightsEventsTable, o.insightsEventsTable),
			},
		},
		{
			version: 5,
			stmts: []string{
				// Client (monitoring tool or integration) of the alert or issue. Adding a column to the partitioned
				// parent also adds it to all existing partitions; with a constant default this is a metadata-only
				// change (no table rewrite). Existing events get ''.
				fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS client TEXT NOT NULL DEFAULT '';`, o.insightsEventsTable),
				// An index on the partitioned parent is created on every existing partition, and on all future partitions.
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s_client_time_idx ON %s (client, occurred_at);`, o.insightsEventsTable, o.insightsEventsTable),
			},
		},
		{
			version: 6,
			stmts: []string{
				// Index for queries by event type across channels. It is created on the parent only, which is instant
				// and locks no partition, so it starts out invalid. New partitions get it automatically; the writer
				// client builds it on the existing partitions one at a time and attaches them (see
				// ensureInsightsPartitionIndexes). issue_id is included for index-only distinct issue counts.
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON ONLY %s (type, occurred_at) INCLUDE (issue_id);`, o.insightsTypeIndex(), o.insightsEventsTable),
				// Hourly event counts, maintained by the writer client (see rollupInsights). The state table holds
				// the time range [covered_from, covered_to) that the counts cover.
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (hour TIMESTAMPTZ NOT NULL, type TEXT NOT NULL, reason TEXT NOT NULL, channel_id TEXT NOT NULL, client TEXT NOT NULL, count BIGINT NOT NULL);`, o.insightsHourlyTable()),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %[1]s_type_idx ON %[1]s (type, hour);`, o.insightsHourlyTable()),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %[1]s_chan_idx ON %[1]s (channel_id, type, hour);`, o.insightsHourlyTable()),
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %[1]s_hour_idx ON %[1]s (hour);`, o.insightsHourlyTable()),
				fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id SMALLINT PRIMARY KEY CHECK (id = 1), covered_from TIMESTAMPTZ NOT NULL, covered_to TIMESTAMPTZ NOT NULL);`, o.insightsHourlyStateTable()),
				// Every role that can read the events table (e.g. a read-only dashboard user) gets read access to
				// the new tables, so that readers use the hourly counts without a manual grant.
				fmt.Sprintf(`DO $$
DECLARE g oid;
BEGIN
	FOR g IN SELECT DISTINCT a.grantee FROM pg_class c, aclexplode(c.relacl) a WHERE c.oid = '%[1]s'::regclass AND a.privilege_type = 'SELECT' AND a.grantee <> c.relowner LOOP
		EXECUTE format('GRANT SELECT ON %[2]s, %[3]s TO %%s', CASE WHEN g = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(g)) END);
	END LOOP;
END $$;`, o.insightsEventsTable, o.insightsHourlyTable(), o.insightsHourlyStateTable()),
			},
		},
		{
			version: 7,
			stmts: []string{
				// Covering index of the low-volume issue lifecycle events, for index-only breakdowns of them (e.g. by
				// route key, or by issue for reopen counts). Every included column has a bounded length, so that an
				// index entry never exceeds the btree limit (attrs is not included for that reason). Like the type
				// index, it is created on the parent only and built on the existing partitions by the writer client.
				fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON ONLY %s %s;`, o.insightsIssueIndex(), o.insightsEventsTable, o.insightsPartitionIndexes()[1].definition),
			},
		},
		{
			version: 8,
			stmts: []string{
				// Drop indexes that are redundant since migration 2: every query on these columns can use the unique
				// indexes instead (open issues by channel and correlation ID, issues by Slack post ID, move mappings).
				fmt.Sprintf(`DROP INDEX IF EXISTS %s_channel_correlation_idx;`, o.issuesTable),
				fmt.Sprintf(`DROP INDEX IF EXISTS %s_channel_slack_post_idx;`, o.issuesTable),
				fmt.Sprintf(`DROP INDEX IF EXISTS %s_is_open_idx;`, o.issuesTable),
				fmt.Sprintf(`DROP INDEX IF EXISTS %s_channel_correlation_idx;`, o.moveMappingsTable),
			},
		},
	}
}

func (o *options) dropStatements() []string {
	return []string{
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.issuesTable),
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.alertsTable),
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.moveMappingsTable),
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.channelProcessingStateTable),
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.insightsEventsTable), // also drops all partitions
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.insightsHourlyTable()),
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.insightsHourlyStateTable()),
		fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE;", o.schemaMigrationsTable),
	}
}
