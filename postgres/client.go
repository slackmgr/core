//nolint:nilnil
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
)

var errNotConnected = errors.New("client is not connected")

// pool defines the interface for database operations.
// This interface is satisfied by *pgxpool.Pool and can be mocked for testing.
type pool interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
	Close()
	Ping(ctx context.Context) error
}

// Client is a PostgreSQL implementation of [github.com/slackmgr/core/manager.DB]. When created with [WithInsightsEnabled] it is also a
// [storage.InsightsSink] and provides a [storage.InsightsReader] (see [Client.InsightsSink] and [Client.InsightsReader]).
type Client struct {
	conn          pool
	insightsConn  pool // dedicated pool for insights, nil unless insights is enabled and connected
	opts          *options
	logger        types.Logger
	mu            sync.Mutex     // guards cancelTTL and cancelInsights during Init/Close
	ttlWg         sync.WaitGroup // tracks the TTL goroutine for graceful drain
	cancelTTL     context.CancelFunc
	insightsWg    sync.WaitGroup // tracks the insights partition maintenance goroutine
	cancelInsight context.CancelFunc
}

var (
	_ storage.InsightsSink           = (*Client)(nil)
	_ storage.InsightsSinkProvider   = (*Client)(nil)
	_ storage.InsightsReaderProvider = (*Client)(nil)
)

// New creates a new [Client] with the given options. [WithUser] and [WithDatabase] are required, all other options have
// defaults. Call [Client.Connect] and [Client.Init] before using the client.
func New(logger types.Logger, opts ...Option) *Client {
	o := newOptions()
	for _, opt := range opts {
		opt(o)
	}

	logger = logger.WithField("plugin", "postgres")

	return &Client{opts: o, logger: logger}
}

// Connect validates the options, and opens and pings the connection pool (and the insights pool, if enabled with
// [WithInsightsEnabled]). Existing pools are closed first. It must complete before the client is used concurrently.
func (c *Client) Connect(ctx context.Context) error {
	// Close existing connections if any to prevent leaks
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}

	if c.insightsConn != nil {
		c.insightsConn.Close()
		c.insightsConn = nil
	}

	if err := c.opts.validate(); err != nil {
		return fmt.Errorf("invalid Postgres db configuration: %w", err)
	}

	config, err := pgxpool.ParseConfig(c.opts.connectionString())
	if err != nil {
		return fmt.Errorf("failed to parse Postgres db connection string: %w", err)
	}

	if c.opts.poolMaxConnections != nil {
		config.MaxConns = *c.opts.poolMaxConnections
	}

	if c.opts.poolMinConnections != nil {
		config.MinConns = *c.opts.poolMinConnections
	}

	if c.opts.poolMinIdleConnections != nil {
		config.MinIdleConns = *c.opts.poolMinIdleConnections
	}

	if c.opts.poolMaxConnectionLifetime != nil {
		config.MaxConnLifetime = *c.opts.poolMaxConnectionLifetime
	}

	if c.opts.poolMaxConnectionIdleTime != nil {
		config.MaxConnIdleTime = *c.opts.poolMaxConnectionIdleTime
	}

	if c.opts.poolHealthCheckPeriod != nil {
		config.HealthCheckPeriod = *c.opts.poolHealthCheckPeriod
	}

	if c.opts.poolMaxConnectionLifetimeJitter != nil {
		config.MaxConnLifetimeJitter = *c.opts.poolMaxConnectionLifetimeJitter
	}

	if c.opts.statementTimeout > 0 {
		sql := fmt.Sprintf("SET statement_timeout = %d", c.opts.statementTimeout.Milliseconds())

		// Set after connecting rather than as a startup parameter, which PgBouncer rejects by default.
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, sql)
			return err
		}
	}

	conn, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("failed to create new Postgres connection pool: %w", err)
	}

	if err := conn.Ping(ctx); err != nil {
		conn.Close()
		return fmt.Errorf("failed to ping Postgres db: %w", err)
	}

	if c.opts.insightsEnabled {
		insightsConn, err := c.connectInsights(ctx)
		if err != nil {
			conn.Close()
			return err
		}

		c.insightsConn = insightsConn
	}

	c.conn = conn

	return nil
}

// Close stops the background goroutines, waits for them to finish, and closes the connection pools. The client can be
// connected again with [Client.Connect].
func (c *Client) Close(_ context.Context) error {
	c.mu.Lock()
	if c.cancelTTL != nil {
		c.cancelTTL()
		c.cancelTTL = nil
	}

	if c.cancelInsight != nil {
		c.cancelInsight()
		c.cancelInsight = nil
	}
	c.mu.Unlock()

	// Drain any in-flight statements before tearing down the pools.
	c.ttlWg.Wait()
	c.insightsWg.Wait()

	if c.insightsConn != nil {
		c.insightsConn.Close()
		c.insightsConn = nil
	}

	if c.conn == nil {
		return nil
	}

	c.conn.Close()

	c.conn = nil

	return nil
}

// migrationLockKey is a stable advisory lock ID used to serialise concurrent
// Init() calls against the same database.
const migrationLockKey = int64(5843298)

// Init runs the schema migrations that are not yet applied, and starts the background TTL cleanup (and the insights
// maintenance, if enabled). It is safe to call more than once, and from several instances at the same time.
//
// The skipSchemaValidation argument is ignored: the migrations always run, and there is no separate
// validation.
func (c *Client) Init(ctx context.Context, _ bool) error {
	if c.conn == nil {
		return errNotConnected
	}

	if err := c.runMigrations(ctx); err != nil {
		return err
	}

	c.mu.Lock()
	if c.cancelTTL == nil && c.opts.ttlCleanupInterval != nil {
		ttlCtx, cancel := context.WithCancel(context.Background())
		c.cancelTTL = cancel
		c.ttlWg.Add(1)

		//nolint:contextcheck // Intentionally using a new context: the TTL goroutine must outlive the Init call.
		go c.runTTLCleanup(ttlCtx)
	}
	c.mu.Unlock()

	if c.opts.insightsEnabled {
		c.startInsightsMaintenance(ctx)
	}

	return nil
}

// DropAllData drops all tables, including the insights tables and the migrations table. [Client.Init] must be called to
// create them again. It is intended for tests.
func (c *Client) DropAllData(ctx context.Context) error {
	if c.conn == nil {
		return errNotConnected
	}

	tx, err := c.conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("failed to begin drop tables transaction: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }() // No-op if committed

	for _, sql := range c.opts.dropStatements() {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("failed to execute drop statement: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("failed to commit drop tables transaction: %w", err)
	}

	return nil
}

// SaveAlert creates or updates an alert. It expires after the alerts time to live (see [WithAlertsTimeToLive]).
func (c *Client) SaveAlert(ctx context.Context, alert *types.Alert) error {
	if c.conn == nil {
		return errNotConnected
	}

	if alert == nil {
		return errors.New("alert cannot be nil")
	}

	if alert.SlackChannelID == "" {
		return errors.New("alert SlackChannelID cannot be empty")
	}

	body, err := json.Marshal(alert)
	if err != nil {
		return fmt.Errorf("failed to marshal alert: %w", err)
	}

	t := time.Now().Add(c.opts.alertsTimeToLive)
	expiresAt := &t

	param1 := alert.UniqueID()
	param2 := AlertModelVersion
	param3 := string(body)
	param4 := expiresAt

	sql := fmt.Sprintf("INSERT INTO %s (id, version, attrs, expires_at) VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, attrs = EXCLUDED.attrs, expires_at = EXCLUDED.expires_at", c.opts.alertsTable)

	if _, err := c.conn.Exec(ctx, sql, param1, param2, param3, param4); err != nil {
		return fmt.Errorf("failed to save alert to Postgres db: %w", err)
	}

	return nil
}

// SaveIssue creates or updates an issue. Closed issues expire after the issues time to live (see
// [WithIssuesTimeToLive]), open issues never expire.
//
// It returns an error if the channel already has another open issue with the same correlation ID, or another issue with
// the same Slack post ID. Issues without a Slack post ID are not subject to the latter.
func (c *Client) SaveIssue(ctx context.Context, issue storage.Issue) error {
	if c.conn == nil {
		return errNotConnected
	}

	if issue == nil {
		return errors.New("issue cannot be nil")
	}

	if issue.ChannelID() == "" {
		return errors.New("channel ID cannot be empty")
	}

	sql, args, err := c.getIssueInsertSQL(issue)
	if err != nil {
		return err
	}

	if _, err := c.conn.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("failed to create or update issue in Postgres db: %w", err)
	}

	return nil
}

// SaveIssues creates or updates multiple issues atomically: if one of them cannot be saved (see [Client.SaveIssue]),
// none of them are.
func (c *Client) SaveIssues(ctx context.Context, issues ...storage.Issue) error {
	if c.conn == nil {
		return errNotConnected
	}

	if len(issues) == 0 {
		return nil
	}

	// Use the simplified SaveIssue method if there's only one issue.
	if len(issues) == 1 {
		return c.SaveIssue(ctx, issues[0])
	}

	for _, issue := range issues {
		if issue == nil {
			return errors.New("issue cannot be nil")
		}

		if issue.ChannelID() == "" {
			return fmt.Errorf("channel ID cannot be empty for issue with ID %s", issue.UniqueID())
		}
	}

	// Use batch for better performance with multiple issues
	batch := &pgx.Batch{}

	for _, issue := range issues {
		sql, args, err := c.getIssueInsertSQL(issue)
		if err != nil {
			return err
		}

		batch.Queue(sql, args...)
	}

	results := c.conn.SendBatch(ctx, batch)

	defer results.Close()

	for range issues {
		if _, err := results.Exec(); err != nil {
			return fmt.Errorf("failed to update issue in Postgres db: %w", err)
		}
	}

	return nil
}

// MoveIssue moves an issue to another channel, by saving it with its new channel ID. The channel ID of the issue must
// already be targetChannelID.
//
// If the issue is not stored in the source channel, it is created in the target channel, so that it is never lost.
func (c *Client) MoveIssue(ctx context.Context, issue storage.Issue, sourceChannelID, targetChannelID string) error {
	if c.conn == nil {
		return errNotConnected
	}

	if issue == nil {
		return errors.New("issue cannot be nil")
	}

	if sourceChannelID == "" {
		return errors.New("source channel ID cannot be empty")
	}

	if targetChannelID == "" {
		return errors.New("target channel ID cannot be empty")
	}

	if sourceChannelID == targetChannelID {
		return errors.New("source and target channel IDs cannot be the same")
	}

	if issue.ChannelID() != targetChannelID {
		return fmt.Errorf("issue channel ID %s does not match target channel ID %s", issue.ChannelID(), targetChannelID)
	}

	// We use the standard SaveIssue method to update the issue.
	// This will update the channel ID and any other attributes of the issue.
	if err := c.SaveIssue(ctx, issue); err != nil {
		return fmt.Errorf("failed to move issue in Postgres db: %w", err)
	}

	return nil
}

// FindOpenIssueByCorrelationID finds the open issue with the given correlation ID in a channel, and returns its ID and
// JSON body. It returns an empty ID and a nil body if there is none. A unique index ensures that there is at most one.
func (c *Client) FindOpenIssueByCorrelationID(ctx context.Context, channelID, correlationID string) (string, json.RawMessage, error) {
	if c.conn == nil {
		return "", nil, errNotConnected
	}

	if channelID == "" {
		return "", nil, errors.New("channel ID cannot be empty")
	}

	if correlationID == "" {
		return "", nil, errors.New("correlation ID cannot be empty")
	}

	param1 := channelID
	param2 := correlationID

	query := fmt.Sprintf("SELECT id, attrs FROM %s WHERE channel_id = $1 AND correlation_id = $2 AND is_open = true AND (expires_at IS NULL OR expires_at > NOW()) LIMIT 1", c.opts.issuesTable)

	row := c.conn.QueryRow(ctx, query, param1, param2)

	var id string
	var body json.RawMessage

	if err := row.Scan(&id, &body); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, nil
		}

		return "", nil, fmt.Errorf("failed to find issue by correlation ID in Postgres db: %w", err)
	}

	return id, body, nil
}

// FindIssueBySlackPostID finds the open or closed issue with the given Slack post ID in a channel, and returns its ID and
// JSON body. It returns an empty ID and a nil body if there is none, or if it has expired. A unique index ensures that
// there is at most one.
func (c *Client) FindIssueBySlackPostID(ctx context.Context, channelID, postID string) (string, json.RawMessage, error) {
	if c.conn == nil {
		return "", nil, errNotConnected
	}

	if channelID == "" {
		return "", nil, errors.New("channel ID cannot be empty")
	}

	if postID == "" {
		return "", nil, errors.New("post ID cannot be empty")
	}

	param1 := channelID
	param2 := postID

	query := fmt.Sprintf("SELECT id, attrs FROM %s WHERE channel_id = $1 AND slack_post_id = $2 AND (expires_at IS NULL OR expires_at > NOW()) LIMIT 1", c.opts.issuesTable)

	row := c.conn.QueryRow(ctx, query, param1, param2)

	var id string
	var body json.RawMessage

	if err := row.Scan(&id, &body); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, nil
		}

		return "", nil, fmt.Errorf("failed to find issue by Slack post ID in Postgres db: %w", err)
	}

	return id, body, nil
}

// FindActiveChannels returns the IDs of all channels with at least one open issue, in no particular order.
func (c *Client) FindActiveChannels(ctx context.Context) ([]string, error) {
	if c.conn == nil {
		return nil, errNotConnected
	}

	query := fmt.Sprintf("SELECT DISTINCT channel_id FROM %s WHERE is_open = true AND (expires_at IS NULL OR expires_at > NOW())", c.opts.issuesTable)

	rows, err := c.conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to find active channels in Postgres db: %w", err)
	}

	defer rows.Close()

	channels := []string{}

	for rows.Next() {
		var channelID string

		if err := rows.Scan(&channelID); err != nil {
			return nil, fmt.Errorf("failed to scan row for active channel: %w", err)
		}

		channels = append(channels, channelID)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over rows for active channels: %w", err)
	}

	return channels, nil
}

// LoadOpenIssuesInChannel returns the JSON bodies of all open issues in a channel, by issue ID.
func (c *Client) LoadOpenIssuesInChannel(ctx context.Context, channelID string) (map[string]json.RawMessage, error) {
	if c.conn == nil {
		return nil, errNotConnected
	}

	if channelID == "" {
		return nil, errors.New("channel ID cannot be empty")
	}

	query := fmt.Sprintf("SELECT id, attrs FROM %s WHERE is_open = true AND channel_id = $1 AND (expires_at IS NULL OR expires_at > NOW())", c.opts.issuesTable)

	rows, err := c.conn.Query(ctx, query, channelID)
	if err != nil {
		return nil, fmt.Errorf("failed to load open issues from Postgres db: %w", err)
	}

	defer rows.Close()

	issues := make(map[string]json.RawMessage)

	for rows.Next() {
		var id string
		var body json.RawMessage

		if err := rows.Scan(&id, &body); err != nil {
			return nil, fmt.Errorf("failed to load open issues from Postgres db: %w", err)
		}

		issues[id] = body
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating over rows in Postgres db: %w", err)
	}

	return issues, nil
}

// SaveMoveMapping creates or updates a move mapping.
func (c *Client) SaveMoveMapping(ctx context.Context, moveMapping storage.MoveMapping) error {
	if c.conn == nil {
		return errNotConnected
	}

	if moveMapping == nil {
		return errors.New("move mapping cannot be nil")
	}

	if moveMapping.ChannelID() == "" {
		return fmt.Errorf("channel ID cannot be empty for move mapping with correlation ID %s", moveMapping.GetCorrelationID())
	}

	body, err := moveMapping.MarshalJSON()
	if err != nil {
		return fmt.Errorf("failed to marshal move mapping: %w", err)
	}

	param1 := moveMapping.UniqueID()
	param2 := MoveMappingModelVersion
	param3 := moveMapping.ChannelID()
	param4 := moveMapping.GetCorrelationID()
	param5 := string(body)

	sql := fmt.Sprintf("INSERT INTO %s (id, version, channel_id, correlation_id, attrs) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, attrs = EXCLUDED.attrs", c.opts.moveMappingsTable)

	if _, err := c.conn.Exec(ctx, sql, param1, param2, param3, param4, param5); err != nil {
		return fmt.Errorf("failed to save move mapping to Postgres db: %w", err)
	}

	return nil
}

// FindMoveMapping returns the JSON body of the move mapping for a channel and correlation ID, or nil if there is none.
func (c *Client) FindMoveMapping(ctx context.Context, channelID, correlationID string) (json.RawMessage, error) {
	if c.conn == nil {
		return nil, errNotConnected
	}

	if channelID == "" {
		return nil, errors.New("channel ID cannot be empty")
	}

	if correlationID == "" {
		return nil, errors.New("correlation ID cannot be empty")
	}

	param1 := channelID
	param2 := correlationID

	query := fmt.Sprintf("SELECT attrs FROM %s WHERE channel_id = $1 AND correlation_id = $2 LIMIT 1", c.opts.moveMappingsTable)

	row := c.conn.QueryRow(ctx, query, param1, param2)

	var body json.RawMessage

	if err := row.Scan(&body); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}

		return nil, fmt.Errorf("failed to find move mapping in Postgres db: %w", err)
	}

	return body, nil
}

// DeleteMoveMapping deletes the move mapping for a channel and correlation ID. It does nothing if there is none.
func (c *Client) DeleteMoveMapping(ctx context.Context, channelID, correlationID string) error {
	if c.conn == nil {
		return errNotConnected
	}

	if channelID == "" {
		return errors.New("channel ID cannot be empty")
	}

	if correlationID == "" {
		return errors.New("correlation ID cannot be empty")
	}

	param1 := channelID
	param2 := correlationID

	query := fmt.Sprintf("DELETE FROM %s WHERE channel_id = $1 AND correlation_id = $2", c.opts.moveMappingsTable)

	if _, err := c.conn.Exec(ctx, query, param1, param2); err != nil {
		return fmt.Errorf("failed to delete move mapping from Postgres db: %w", err)
	}

	return nil
}

// SaveChannelProcessingState creates or updates the processing state of a channel. Timestamps are stored with microsecond
// precision, and the created time of an existing state is not changed.
func (c *Client) SaveChannelProcessingState(ctx context.Context, state *storage.ChannelProcessingState) error {
	if c.conn == nil {
		return errNotConnected
	}

	if state == nil {
		return errors.New("processing state cannot be nil")
	}

	if state.ChannelID == "" {
		return errors.New("channel ID cannot be empty")
	}

	param1 := state.ChannelID
	param2 := ChannelProcessingStateModelVersion
	param3 := state.ChannelID
	param4 := state.Created
	param5 := state.LastProcessed
	var param6 *time.Time
	if !state.LastChannelActivity.IsZero() {
		param6 = &state.LastChannelActivity
	}
	param7 := state.OpenIssues

	sql := fmt.Sprintf("INSERT INTO %s (id, version, channel_id, created, last_processed, last_channel_activity, open_issues) VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, last_processed = EXCLUDED.last_processed, last_channel_activity = EXCLUDED.last_channel_activity, open_issues = EXCLUDED.open_issues", c.opts.channelProcessingStateTable)

	if _, err := c.conn.Exec(ctx, sql, param1, param2, param3, param4, param5, param6, param7); err != nil {
		return fmt.Errorf("failed to save channel processing state to Postgres db: %w", err)
	}

	return nil
}

// FindChannelProcessingState returns the processing state of a channel, or nil if there is none.
func (c *Client) FindChannelProcessingState(ctx context.Context, channelID string) (*storage.ChannelProcessingState, error) {
	if c.conn == nil {
		return nil, errNotConnected
	}

	if channelID == "" {
		return nil, errors.New("channel ID cannot be empty")
	}

	param1 := channelID

	query := fmt.Sprintf("SELECT channel_id, created, last_processed, last_channel_activity, open_issues FROM %s WHERE id = $1", c.opts.channelProcessingStateTable)

	row := c.conn.QueryRow(ctx, query, param1)

	var state storage.ChannelProcessingState
	var lastChannelActivity *time.Time

	if err := row.Scan(&state.ChannelID, &state.Created, &state.LastProcessed, &lastChannelActivity, &state.OpenIssues); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil // No processing state found for the channel
		}

		return nil, fmt.Errorf("failed to find channel processing state in Postgres db: %w", err)
	}

	state.Created = state.Created.UTC()
	state.LastProcessed = state.LastProcessed.UTC()

	if lastChannelActivity != nil {
		state.LastChannelActivity = lastChannelActivity.UTC()
	}

	return &state, nil
}

func (c *Client) getIssueInsertSQL(issue storage.Issue) (string, []any, error) {
	body, err := issue.MarshalJSON()
	if err != nil {
		return "", nil, fmt.Errorf("failed to marshal issue: %w", err)
	}

	var expiresAt *time.Time

	if !issue.IsOpen() {
		t := time.Now().Add(c.opts.issuesTimeToLive)
		expiresAt = &t
	}

	param1 := issue.UniqueID()
	param2 := IssueModelVersion
	param3 := issue.ChannelID()
	param4 := issue.GetCorrelationID()
	param5 := issue.IsOpen()
	var param6 *string
	if postID := issue.CurrentPostID(); postID != "" {
		param6 = &postID
	}
	param7 := string(body)
	param8 := expiresAt

	statement := fmt.Sprintf("INSERT INTO %s (id, version, channel_id, correlation_id, is_open, slack_post_id, attrs, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version, channel_id = EXCLUDED.channel_id, is_open = EXCLUDED.is_open, slack_post_id = EXCLUDED.slack_post_id, attrs = EXCLUDED.attrs, expires_at = EXCLUDED.expires_at", c.opts.issuesTable)
	args := []any{param1, param2, param3, param4, param5, param6, param7, param8}

	return statement, args, nil
}

func (c *Client) runMigrations(ctx context.Context) error {
	// Bootstrap: create the migrations tracking table. Safe to run on every
	// startup — it is a no-op if the table already exists.
	_, err := c.conn.Exec(ctx, fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			version    INTEGER                  PRIMARY KEY,
			applied_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
		)`, c.opts.schemaMigrationsTable))
	if err != nil {
		return fmt.Errorf("failed to create migrations table: %w", err)
	}

	for _, m := range c.opts.migrations() {
		if err := c.applyMigration(ctx, m); err != nil {
			return err
		}
	}

	return nil
}

func (c *Client) applyMigration(ctx context.Context, m migration) error {
	tx, err := c.conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("failed to begin migration %d: %w", m.version, err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	// Migrations may take a long time on a large database, and so may waiting for another instance to run them.
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = 0"); err != nil {
		return fmt.Errorf("failed to disable the statement timeout for migration %d: %w", m.version, err)
	}

	// Advisory lock serialises concurrent Init() calls within the same database.
	// The lock is automatically released when the transaction ends.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockKey); err != nil {
		return fmt.Errorf("failed to acquire migration lock for version %d: %w", m.version, err)
	}

	// Re-check under lock — another instance may have applied this migration
	// while we were waiting.
	var applied bool
	if err := tx.QueryRow(ctx,
		fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE version = $1)", c.opts.schemaMigrationsTable),
		m.version,
	).Scan(&applied); err != nil {
		return fmt.Errorf("failed to check migration %d status: %w", m.version, err)
	}

	if applied {
		// Commit to release the advisory lock; Rollback in defer is then a no-op.
		return tx.Commit(ctx)
	}

	for _, stmt := range m.stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("failed to execute migration %d: %w", m.version, err)
		}
	}

	if _, err := tx.Exec(ctx,
		fmt.Sprintf("INSERT INTO %s (version) VALUES ($1)", c.opts.schemaMigrationsTable),
		m.version,
	); err != nil {
		return fmt.Errorf("failed to record migration %d: %w", m.version, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("failed to commit migration %d: %w", m.version, err)
	}

	return nil
}

func (c *Client) runTTLCleanup(ctx context.Context) {
	defer c.ttlWg.Done()

	ticker := time.NewTicker(*c.opts.ttlCleanupInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.deleteExpiredRows(ctx)
		}
	}
}

const (
	// defaultTTLCleanupBatchPause is the pause between consecutive delete batches, giving
	// other workloads room on the database while a large backlog is being removed.
	defaultTTLCleanupBatchPause = 50 * time.Millisecond

	// ttlCleanupStatementTimeout bounds the duration of a single delete batch.
	ttlCleanupStatementTimeout = 30 * time.Second

	// ttlCleanupMaxRunDuration bounds the total duration of a single cleanup run.
	// Remaining expired rows are deleted in the next run.
	ttlCleanupMaxRunDuration = 10 * time.Minute
)

// deleteExpiredRows deletes expired alerts and issues in bounded batches.
// Each batch is a separate short transaction, so a large backlog never produces a
// single long-running delete. Rows are selected with FOR UPDATE SKIP LOCKED, so
// concurrent cleanup runs from multiple instances work on disjoint rows instead of
// blocking each other.
func (c *Client) deleteExpiredRows(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, ttlCleanupMaxRunDuration)
	defer cancel()

	if n, err := c.deleteExpiredRowsInTable(ctx, c.opts.alertsTable); err != nil {
		c.logger.Errorf("failed to delete expired alerts (%d deleted before the error): %v", n, err)
	}

	if n, err := c.deleteExpiredRowsInTable(ctx, c.opts.issuesTable); err != nil {
		c.logger.Errorf("failed to delete expired issues (%d deleted before the error): %v", n, err)
	}
}

// deleteExpiredRowsInTable deletes expired rows from a single table in batches,
// until no expired rows remain or the context is done. It returns the number of deleted rows.
func (c *Client) deleteExpiredRowsInTable(ctx context.Context, table string) (int64, error) {
	sql := fmt.Sprintf(
		"DELETE FROM %s WHERE id IN (SELECT id FROM %s WHERE expires_at IS NOT NULL AND expires_at < NOW() LIMIT $1 FOR UPDATE SKIP LOCKED)",
		table, table,
	)

	batchSize := c.opts.ttlCleanupBatchSize
	var total int64

	for {
		batchCtx, cancel := context.WithTimeout(ctx, ttlCleanupStatementTimeout)
		tag, err := c.conn.Exec(batchCtx, sql, batchSize)
		cancel()

		if err != nil {
			return total, err
		}

		total += tag.RowsAffected()

		if tag.RowsAffected() < int64(batchSize) {
			return total, nil
		}

		select {
		case <-ctx.Done():
			return total, nil
		case <-time.After(c.opts.ttlCleanupBatchPause):
		}
	}
}
