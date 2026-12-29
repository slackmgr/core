# storage

The data types and interfaces shared by Slack Manager and its database. The database interface itself is [`manager.DB`](../manager/db.go).

- **Production:** use the [`postgres`](../postgres) package.
- **Tests and local development:** `InMemoryDB`. Do not use it in production.

## Custom databases

Implement `manager.DB`, using the types in this package. The requirements are in its documentation. In short:

- Issues and move mappings are opaque. Store the JSON from `MarshalJSON`, together with the values of the interface methods (`Issue`, `MoveMapping`) as keys. Never depend on the fields in the JSON.
- `SaveIssues` should be atomic, reads must be strongly consistent, and a channel cannot have two open issues with the same correlation ID, or two issues with the same Slack post ID.
- Correlation IDs may be chosen by the client. They are not unique, and not safe as a database key without encoding.
- `ChannelProcessingState` tracks when a channel was last processed, so that several manager instances do not process it at the same time.

Connecting to and initializing the database is up to the host application, and not part of the interface.

## Insights

Insights is an optional, queryable record of what the Slack Manager does: alert outcomes, issue lifecycle, user commands, Slack posts, periodic channel snapshots and the per-minute alert rate limit level of each channel. It complements logs and metrics with a per-channel, per-issue, human-oriented view for dashboards.

### InsightsEvent

```go
type InsightsEvent struct {
    Time             time.Time
    Type             InsightsEventType  // e.g. "alert.grouped", "issue.archived", "command.executed"
    Reason           string             // sub-classification, depends on Type
    ChannelID        string
    RelatedChannelID string             // e.g. move target
    IssueID          string
    CorrelationID    string
    Severity         types.AlertSeverity
    PrevSeverity     types.AlertSeverity
    RouteKey, AlertType, Host, Author string
    Client           string             // effective client of the alert (types.Alert.EffectiveClient), max 100 chars
    ActorID, ActorName string           // Slack user (commands)
    Count            int
    Detail           string             // short free text, max 200 chars
    Values           map[string]float64 // numeric facts, e.g. "open_s", "time_to_resolve_s"
}
```

Events carry identifiers and classifications only, never alert content. They do include some personal data: the alert `Host` and `Author`, the `Client` (which falls back to the alert `Username`, and some integrations post as a person), and the Slack user ID and real name of users who run commands (`ActorID`, `ActorName`). Keep this in mind when choosing the storage retention. Every event type, reason and value key is defined as a documented constant (`InsightsEvent*`, `InsightsReason*`, `InsightsValue*`). Events are best-effort: they may be lost (e.g. buffer overflow), in which case an `insights.gap` event records how many were lost.

### Interfaces

All insights interfaces are optional. A database without insights support works as usual.

| Interface | Purpose |
|---|---|
| `InsightsSink` | `WriteInsightsEvents(ctx, []InsightsEvent)`: persists a batch of events. Must not share connection capacity or transactions with regular writes. |
| `InsightsSinkProvider` | Optionally implemented by a database. Returns the sink, or nil when recording is disabled. |
| `InsightsReader` | Query primitives: `CountInsightsEvents` (grouped counts, time buckets, distinct counts, top-N), `InsightsValueStats` (sum/avg/min/max/percentiles of a value), `ListInsightsEvents` (cursor-paginated listing), `LoadOpenIssues`. Must only require read privileges. |
| `InsightsReaderProvider` | Optionally implemented by a database. Returns the reader, or nil. |

`ErrInsightsNotSupported` is returned when insights are not available. Queries (`InsightsCountQuery`, `InsightsStatsQuery`, `InsightsListQuery`) have a `Validate()` method enforcing shared limits, e.g. a maximum time range of 366 days and at most 2000 time buckets.

Count and stats queries can group by the dimensions `bucket`, `channel`, `related_channel`, `type`, `reason`, `severity`, `route_key`, `alert_type`, `host`, `author`, `client`, `actor`, `correlation_id` and `issue` (`InsightsDimension*`). `InsightsFilter` filters on the time range (required), the list fields `ChannelIDs`, `RelatedChannelIDs`, `Types`, `Reasons`, `Severities`, `RouteKeys` and `Clients` (each at most `MaxInsightsFilterValues` values, matching any of them), and the single values `IssueID`, `CorrelationID` and `ActorID`. Events without a client (e.g. `channel.stats`, `channel.rate_limit`, `insights.gap`) never match a `Clients` filter.

Count and stats queries return at most `MaxInsightsRows` (10,000) groups. With an explicit `Limit` (e.g. top-N), further groups are silently dropped. Without one, a query matching more groups fails with `ErrInsightsTooManyRows` rather than returning a truncated result.
