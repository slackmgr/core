//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/slackmgr/core/postgres"
	"github.com/slackmgr/types"
)

var client *postgres.Client

const integrationInsightsTable = "__insights_events_integration_test"

func TestMain(m *testing.M) {
	ctx := context.Background()
	c := postgres.New(
		&types.NoopLogger{},
		postgres.WithHost("localhost"),
		postgres.WithPort(5432),
		postgres.WithUser("postgres"),
		postgres.WithPassword("qwerty"),
		postgres.WithDatabase("slack_manager"),
		postgres.WithSSLMode(postgres.SSLModeDisable),
		postgres.WithIssuesTable("__issues_integration_test"),
		postgres.WithAlertsTable("__alerts_integration_test"),
		postgres.WithMoveMappingsTable("__move_mappings_integration_test"),
		postgres.WithChannelProcessingStateTable("__channel_processing_state_integration_test"),
		postgres.WithSchemaMigrationsTable("__schema_migrations_integration_test"),
		postgres.WithTTLCleanupDisabled(),
		postgres.WithInsightsEnabled(),
		postgres.WithInsightsEventsTable(integrationInsightsTable),
	)

	err := c.Connect(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Ensure the database is clean before running tests
	err = c.DropAllData(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, fmt.Errorf("failed to drop integration test tables: %w", err))
		os.Exit(1)
	}

	err = c.Init(ctx, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	client = c

	code := m.Run()

	err = client.DropAllData(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, fmt.Errorf("failed to drop integration test tables: %w", err))
		os.Exit(1)
	}

	err = client.Close(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, fmt.Errorf("failed to close client: %w", err))
		os.Exit(1)
	}

	os.Exit(code)
}
