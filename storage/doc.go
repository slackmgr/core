// Package storage contains the data types and interfaces shared by the Slack Manager and its database.
//
//   - [Issue], [MoveMapping] and [ChannelProcessingState] are what the manager saves. Issues and move mappings are
//     opaque to the database: it stores them as JSON, and must not depend on their fields.
//   - [InsightsEvent] is a structured, queryable record of what the Slack Manager did (alert outcomes, issue
//     lifecycle, commands, Slack posts, channel snapshots). [InsightsSink] and [InsightsReader] record and query
//     the events. Support for them is optional: a database that has it implements [InsightsSinkProvider] and
//     [InsightsReaderProvider].
//   - [InMemoryDB] is an in-memory database for tests and local development. Do not use it in production.
//
// The database interface itself is [github.com/slackmgr/core/manager.DB], and the implementation for production use
// is in [github.com/slackmgr/core/postgres].
package storage
