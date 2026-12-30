# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.51.0] - 2026-12-30

### Added
- Optional `domain` field on routes (`Route.Domain`): free text that does not affect routing, like `owner`. Returned by `GET /routes` and `GET /routes/match`. `APISettings.Warnings` reports domains that are only different in case. v0.50.0 rejects settings files with this field (`config.ParseAPISettings`), so upgrade before using it

### Changed
- Requires `github.com/slackmgr/types` v0.27.0

## [0.50.0] - 2026-12-29

### Added
- `config.ParseAPISettings`: parses and validates a YAML file with API settings. It rejects unknown and duplicate fields, values that are not text, missing values and multiple YAML documents. Applications should use it instead of decoding the file themselves
- `APISettings.Warnings`: describes settings that are valid, but probably not intended
- `check-routing` command: validates an API settings file with the same rules, and shows how its routing differs from another version

### Changed
- **Breaking:** channel IDs in the API settings (routing rules, routes, fallback and access rules) must start with `C`, `G` or `D`, and have only uppercase letters and digits. Channel names such as `mycompliance`, and channel IDs in lowercase, were accepted before

### Fixed
- `APISettings.InitAndValidate` no longer panics if a routing rule is null

## [0.49.0] - 2026-12-29

### Added
- `postgres` package: the PostgreSQL database, moved from `github.com/slackmgr/plugins/postgres`. Options, tables and data are the same as in v0.11.1, and there are no new migrations
- `storage` package: the types shared by the manager and the database, and `InMemoryDB`, moved from `github.com/slackmgr/types`

### Changed
- **Breaking:** the database interface is now `manager.DB`, moved from `types.DB`. It no longer has `Init` and `DropAllData`, which the manager never called: the host application calls them on the database client
- **Breaking:** `insights.NewFromDB` and `insights.WithDB` accept the new interface `insights.IssueReader`, which all databases implement
- **Breaking:** requires `github.com/slackmgr/types` v0.26.0

Migration of host applications (alert clients are not affected):

| Before | After |
|---|---|
| `github.com/slackmgr/plugins/postgres` | `github.com/slackmgr/core/postgres` (remove the plugin from `go.mod`, it does not work with this version) |
| `types.DB` | `manager.DB` |
| `types.InMemoryDB`, `types.NewInMemoryDB` | `storage.InMemoryDB`, `storage.NewInMemoryDB` |
| `types.Issue`, `types.MoveMapping`, `types.ChannelProcessingState` | `storage.Issue`, `storage.MoveMapping`, `storage.ChannelProcessingState` |
| `types.Insights*`, `types.ErrInsights*`, `types.MaxInsights*`, `types.DefaultInsightsPageSize` | The same names in `storage` |
| `db.Init(...)` on a `types.DB` variable | Call it on the client (`*postgres.Client`) |

`storage` is `github.com/slackmgr/core/storage`. Upgrade `core` and `types` in the same change.

## [0.48.2] - 2026-12-28

### Changed
- Bump `github.com/slackmgr/types` to v0.25.0 (removes `dbtests`, documents the requirements for `DB` implementations)

## [0.48.1] - 2026-12-28

### Fixed
- Only one issue could be saved per channel that does not accept posts (e.g. an archived channel) when using the Postgres plugin, since all such issues had the same placeholder Slack post ID. New alerts were retried over and over, and no issues in the channel were updated or archived. The placeholder is no longer exposed as a post ID to the database

## [0.48.0] - 2026-12-23

### Added
- Routes: an alternative, more compact format for the routing configuration in `APISettings` (`routes`, `keySeparators` and `fallback`), with one entry per team and a channel per alert type. The longest matching key decides which route is used, regardless of the order. Existing `routingRules` work as before, but the two formats cannot be combined. See [Routes](README.md#routes)
- `GET /routes` and `GET /routes/match` return the routes, and the route and channel for a route key. They return HTTP 404 when the server is not configured with routes. `GET /mappings` and `GET /mappings/match` return routes translated to routing rules
- `APISettings.MatchRoute`, `APISettings.UsesRoutes` and `APISettings.EffectiveRoutingRules`
- Requires `github.com/slackmgr/types` v0.24.0

## [0.47.0] - 2026-12-22

### Changed
- Code blocks in `text` and `textWhenResolved` are posted as rich text instead of mrkdwn, so that code copied from Slack keeps its spaces. Slack replaces spaces with non-breaking spaces when code is copied from mrkdwn, which broke YAML, for example. Alerts need no change:
  - Long code blocks are no longer split
  - A known language tag after the opening fence (such as `yaml`) gives syntax highlighting, and is not shown. Plain URLs in highlighted code are not clickable. Code with labelled links, and code in posts that are marked as deleted, is not highlighted, since Slack then hides the URLs and the strikethrough
  - Code blocks with mentions, code blocks that are quoted or wrapped in formatting characters, and texts that would give more than 30 blocks are still posted as mrkdwn

### Fixed
- Code in posts that are marked as deleted lost its `_`, `*` and `~` characters
- Long texts that ended with a code block got code fences around the text before it, and long code blocks elsewhere in the text lost their fences when split
- A text that started with a code fence directly followed by a `<...>` token of more than 2700 characters, and ended with a code fence, made the manager loop until it ran out of memory

## [0.46.0] - 2026-12-22

### Changed
- **Breaking:** the API rejects alerts with webhook inputs that Slack cannot show in the confirmation dialog: text inputs without `description`, checkbox inputs without `label` or `options`, and checkbox options without `text` (empty or only whitespace). The manager discards such alerts if they are already in the queue. Requires `github.com/slackmgr/types` v0.23.0
- **Breaking:** the API rejects alerts with a `link` that is not an `http` or `https` URL, has whitespace, `<` or `>`, or is longer than 3000 characters

### Fixed
- An alert with a null item in `fields` was accepted by the API, and made the manager panic. It is now rejected
- A `link` with a mention, such as `<!channel>`, notified the channel
- Alerts that exceeded the limits of Slack when rendered got no Slack post (`invalid_blocks`):
  - More than 10 `fields` are split into several blocks
  - Headers that become too long when `:status:` is replaced or mentions are neutralized are truncated
  - `:status:` in the text is replaced before the text is split into blocks
  - Long texts are split into blocks also in posts that are marked as deleted
- The issue details dialog did not open if the correlation ID or route key had a backslash or line break, and could exceed the limits of Slack with a long route key. Quotes were escaped as HTML entities, which Slack does not decode
- The confirmation dialog of a webhook button did not open (`invalid_arguments` from Slack) if an input had no label. For issues saved before such alerts were rejected, text inputs without `description` and checkbox inputs without `label` are now labelled with their ID, checkbox options without `text` show their value (truncated to 75 characters), and checkbox inputs without options are left out of the dialog

## [0.45.0] - 2026-12-18

### Added
- `APISettings.StrictAlertTypes` (`strictAlertTypes`): alert types that are only routed by rules with that exact `alertType`. Rules without `alertType` are skipped for them at every precedence level, including the untyped match-all rule, so unmatched alerts of a strict type go to the match-all rule with that type. `InitAndValidate` requires such a match-all rule for every strict type
- `GET /mappings` returns `strictAlertTypes`

## [0.44.0] - 2026-12-18

### Added
- `AlertChannelSettings.AlwaysShowOptionButtons` (`alwaysShowOptionButtons`): always shows the issue option buttons (move issue, issue details) on issue posts in a single channel, like the global `ManagerSettings.AlwaysShowOptionButtons` does for all channels
- `ManagerSettings.ShowOptionButtons(channelID)`

## [0.43.0] - 2026-12-17

### Added
- Recipient of issues in direct messages: read-only consumers of insights can now tell that an issue is in a direct message, who the recipient is, and which team owns it, without a Slack token
  - Manager: the recipient's Slack user ID and name (real name, else display name) are stored on the issue (`recipientUserId` and `recipientName` of the last alert), looked up with `conversations.info` and `users.info` at most once per channel info cache TTL. Existing open issues in direct messages get them in the next processing cycle. They are kept after a handoff. Email addresses are never stored
  - API: alerts routed to a recipient are queued with the route channel (new `routeChannelId` field in the alert queue body, set only by the API): the channel of the routing rule that the route key and alert type match (match-all rules skipped). Unlike the handoff channel, it is set even if the handoff is disabled or not allowed. It is informational only, and not authorized
  - Insights: `OpenIssue` has `IsDirectMessage`, `HandedOff`, `RecipientUserID`, `RecipientName`, `RouteChannelID` and `HandoffChannelID`, and `ChannelState` has `IsDirectMessage`, `RecipientUserID` and `RecipientName`. `IsDirectMessage` is derived from the channel ID, so it is also set for older issues. New function `insights.IsDirectMessageChannel`
  - Manager: channel snapshots (`channel.stats` insights events) of direct messages carry the recipient as actor (`ActorID`, `ActorName`), and the recipient name as `Detail` (instead of the channel ID)
  - Insights: new `Service.ChannelLabels`, which returns the latest name of each channel with snapshots in a time range, and the recipient of each direct message, so that past activity can be labelled, also for channels and direct messages that no longer have open issues

### Changed
- Bump `github.com/slackmgr/types` to v0.22.1 (documents the recipient on `channel.stats` events of direct messages)

## [0.42.1] - 2026-12-16

### Fixed
- Manager: the handoff button was shown on direct message issues without `issueFollowUpEnabled`. Such issues are fire-and-forget, and archived 30 seconds after the alert is received, so a click after that only replied that the issue could no longer be handed off. The handoff now requires follow-up: the button, the click and the handoff command all check it
- Manager: the handoff button stayed on the Slack post of an archived issue when the post had no webhook buttons, since only webhook buttons were checked when deciding whether to update the post. The post is now also updated when it may still show the handoff button. With follow-up required, the button is normally removed when the issue is resolved, so this mostly affects posts created by v0.42.0
- Manager: an escalation with `moveToChannel` on a handed off issue (from an alert sent straight to its new channel) blocked the issue. Every processing cycle, the move was ignored, but the issue was treated as moved: it was never updated in Slack or saved, so the escalated severity and mentions and newer alert text were lost, and `issues_escalated_total` was incremented every cycle. Escalations of handed off issues now apply their severity and mentions, without the move
- Manager: the handoff notice in the direct message showed the `:status:` placeholder of the alert header literally (e.g. "handed off *:status: Disk full*"). The placeholder is now removed from the title, and whitespace collapsed. It is not replaced with the status emoji, since the notice is never updated. A header that is empty without the placeholder falls back to the fallback text (also without the placeholder), and else gives "handed off this issue"
- Manager: a handoff, user move or escalation move into a channel that already had an open issue with the same correlation ID gave two open issues with that correlation ID in the channel. With the in-memory DB, every later lookup failed, so alerts for it were retried for ever. With Postgres, new alerts updated one of the issues, and the other was never resolved by them. Such moves are now refused before anything is changed: the handoff button and the "Move issue" dialog reply that the channel already has an open issue for the same alert, and an escalation applies its severity and mentions without the move (and tries the move again in the next cycle)

## [0.42.0] - 2026-12-16

### Added
- Handoff of issues in direct messages: an alert routed to a recipient (`recipientKey`) that also has a `routeKey` gets a button that lets the recipient hand the issue off to the channel that the route key and alert type map to. The issue is moved to that channel for good: it cannot be moved back, or on to another channel. See the README, "Handing off direct message issues"
  - API: the channel is looked up with the routing rules (match-all rules skipped) and queued with the alert (new `handoffChannelId` field in the alert queue body, set only by the API). If channel authorization is enabled and the caller may not send alerts to the channel, the alert is accepted without the button
  - Alert field `handoff` (`types.Handoff`): `buttonText` overrides the button text, and `disabled` turns the handoff off. Added to the OpenAPI spec
  - Manager setting `handoffButtonText` (default "Move to team channel")
  - The button has a confirmation dialog, and sends a `move_issue` command. After the move, a notice is posted in the direct message
  - Move mappings of handed off issues are deleted when the issue is archived, like those of escalations, so a new issue with the same correlation ID starts in the direct message again
  - Handoffs are recorded as `issue.moved` insights events with the reason `handoff`

### Changed
- Bump `github.com/slackmgr/types` to v0.22.0 (`Alert.Handoff`)

## [0.41.0] - 2026-12-16

### Changed
- REST API: each request is logged once, with a constant message that says what happened, instead of a generic `Request` line plus a separate line where the error occurred. A failed request logged two errors (e.g. "Request failed" and "Request", or "Request authentication failed" and "Request", or "Panic recovered" and "Request"), neither with all the details. See README "Request Log" for the messages
  - Messages: `Request completed`, `Request rejected` (4xx, with the rejection reason in `reason`), and for server errors a message by cause, e.g. `Failed to queue alert`, `Slack channel lookup failed`, `Authentication failed`, `Panic recovered`, `Request timed out`, with `Request failed` for other server errors
  - The error is in the field `error` (was `errors`, and not set by the API itself). New fields: `reason`, `auth_result`, `stack` and `error_report_error`
  - A client error report that cannot be queued is logged with the request (`error_report_error`), instead of as a separate "Failed to queue client error alert" error
  - A broken pipe or connection reset while writing the response is logged at debug level as `Client closed request`, instead of as a "Connection error" error
  - Without `LogJSON`, gin's text logger still logs every request, and the injected logger now logs the requests that did not complete, with the same messages
- Grafana dashboard: `client_closed_request` in the descriptions of "Rejected Alerts by Reason" and "Authentication Results" (with a color), and status 499 in the description of "HTTP Error Rate"

### Fixed
- REST API: a request whose client closed the connection before the response was logged as a server error, twice ("Request failed" and the request log, both with status 500), and reported to the error report channel (`ErrorReportChannelID`), whose send also failed. Whichever step was running failed with `context canceled`: queuing the alerts, the channel lookup, the recipient resolver, the channel authorizer or the authenticator. Such requests now get status 499 (client closed request), which the client never receives, are logged at debug level, and are not reported. A `context.Canceled` error while the request context is still live stays a server error
  - The rejected alerts are counted as `alerts_rejected_total{reason="client_closed_request"}`, and authentication failures as `http_auth_requests_total{result="client_closed_request"}`
  - A rate limit check cancelled by the client is logged at debug level, and no longer counted in `http_alert_rate_limiter_errors_total`

## [0.40.1] - 2026-12-15

### Fixed
- Manager: webhook buttons stayed on the Slack post after the issue was archived, and a click replied that no active issue was found. This affected buttons with `displayMode` `always` or `resolved_issue`, and buttons on fire-and-forget alerts. The buttons are now removed when the issue is archived, and a click on a button that is still shown replies that the issue has been archived
  - The post is updated by a new internal `remove_archived_buttons` command, sent to the command queue after the archived issues are saved (at most 10 per channel per processing run), so it never delays or fails the archiving
  - The update never waits for Slack rate limits (new `chat.update` no-wait call) and never saves the issue. After a rate limit, transient error or timeout, the command is sent to the queue again, at most 3 attempts, so that other queued commands in the channel run first
  - Remove archived buttons commands are counted in `commands_processed_total{action="remove_archived_buttons"}`, and are not recorded as insights command events
- Command queue deduplication IDs now include the Slack post ID, so that commands sent for several posts at the same time are never deduplicated

### Changed
- Grafana dashboard: color for the `remove_archived_buttons` action in "Commands Processed by Action"

## [0.40.0] - 2026-12-14

### Fixed
- Manager: alerts that can never be processed are discarded (acked) instead of nacked and redelivered until they reach the dead letter queue. With SQS FIFO and Pub/Sub ordering, a redelivered alert also held back the later alerts in its channel, and with Redis Streams it was retried every two minutes with no limit. Discarded alerts are counted as `queue_messages_processed_total{result="discarded"}` and recorded as `alert.dropped` insights events
  - Alerts without a `slackChannelId`, which can only be written directly to the manager queue (reason `invalid`)
  - Alerts whose move mapping in the database cannot be read, in the coordinator and in the channel manager re-check (new reason `corrupt_move_mapping`)
- NUL characters (U+0000) are removed from alerts, in the API (`types.Alert.Clean`) and in the manager coordinator for alerts already queued. PostgreSQL cannot store them, so an alert with one failed on every retry, and an alert for a new issue posted a new Slack message on every retry

### Changed
- Requires `github.com/slackmgr/types` v0.21.0

## [0.39.1] - 2026-12-11

### Fixed
- Manager: alerts without a `correlationId` failed in the coordinator, because the move mapping lookup ran before the default correlation ID was set, and every DB implementation rejects an empty correlation ID. The alert was nacked and redelivered until it reached the dead letter queue, logging an error each time. The default correlation ID is now set before routing, from the original channel
- Bump `golang.org/x/net` to v0.64.0 (GO-2026-7052, GO-2026-7051), with `golang.org/x/crypto` v0.60.0 and `golang.org/x/sys` v0.50.0
- API: data race when more than one `Server` builds its engine in the same process. `gin-contrib/timeout` replaces a package variable on every `timeout.New` call, which raced with engines already serving requests. The timeout middleware is now built once per process. This also made the `restapi` tests fail at random under the race detector

## [0.39.0] - 2026-12-09

### Added
- Insights: the API server records the alert rate limit level of each channel, as one `channel.rate_limit` event per channel, minute and API instance (`types.InsightsEventChannelRateLimit`). Values: lowest number of tokens left in the bucket during the minute (`rate_limit_tokens_min`), bucket size (`rate_limit_burst`) and checks in which the channel had too few tokens (`rate_limit_denied`); `Count` is the number of checks. Nothing is recorded when the rate limit check fails open
- `AlertChannelSettings.AllMembersCanHandleIssues` (`allMembersCanHandleIssues`): lets every member of a channel resolve, mute and terminate issues with reactions, without being an admin. Moving issues to the channel and webhooks for channel admins still require admin rights. The greeting for users who join such a channel explains the emoji actions
- `ManagerSettings.AllMembersCanHandleIssues(channelID)`

### Changed
- Requires `github.com/slackmgr/types` v0.20.0

### Fixed
- README and `config` doc comments: muting an issue (`:mask:`) does not stop escalation. The docs said it did; the code never has

## [0.38.1] - 2026-12-08

### Fixed
- Client error alerts in the error report channel keep `<` and `>` in the error message (escaped for Slack), so validation errors show `expected value >=30` instead of `expected value =30`

## [0.38.0] - 2026-12-08

### Added
- Email mentions: `<@jane@example.com>` (optionally `<@jane@example.com|Jane>`) in the alert text, and `<@jane@example.com>` in escalation `slackMentions`, are translated to Slack user mentions by the API server before the alert is queued. All distinct addresses in a request are looked up once, in parallel, without waiting for Slack rate limits, within `APIConfig.MentionLookupTimeoutMs` (default 5000, 100–10,000) in total. At most 10 distinct addresses are looked up per alert text. Unresolved email mentions never fail the alert: they are posted as plain text (label, or else the address), and dropped from escalations.
- User group mentions in escalations: `slackMentions` accepts `<!subteam^S0123456789>`, and handles (`@oncall`). The API translates handles in escalations, and plain handles in the alert text, to user group mentions when a user group has the handle (using the new cached `usergroups.list` lookup, within the same `APIConfig.MentionLookupTimeoutMs`). Other handles, and handles that cannot be looked up, are posted as they are, so Slack resolves the handles of users.
- Metric `group_mention_lookups_total{result}` (`resolved`, `not_found`, `error`, `timeout`), with a new dashboard panel "Group Mention Lookups by Result" in the Alert intake row
- Metric `email_mention_lookups_total{result}` (`resolved`, `not_found`, `error`, `timeout`, `over_limit`), with a new dashboard panel "Email Mention Lookups by Result" in the Alert intake row
- `restapi.SlackClient.LookupUserIDByEmailNoWait` and `restapi.SlackClient.ListUserGroupHandlesNoWait`
- Mention rules in the `text` and `slackMentions` descriptions of the OpenAPI spec

### Changed
- `@everyone` is neutralized to `@everyone` in bold, like other muted mentions, instead of `*everyone*`
- Muted and removed mentions without a label are shown with the name of the user (display name, else real name) or the handle of the user group, as `@Name` in bold that notifies no one, instead of the raw ID (`*U0123456789*`). Names are looked up when the post is created or updated, with the cached `users.info` and the new cached `usergroups.list` lookup (at most 2 seconds per post), and the ID is shown if the lookup fails. Labelled mentions still show their label. New `slack_action` value `usergroups.list` in `slack_client_cache_requests_total`, with a color override in the dashboard panels "Slack Client Cache Hit Ratio" and "Stale Lookups Served"
- Mentions are muted one by one: a mention that notified within the last hour is muted, while new mentions in the same text still notify. Before, all mentions were compared as one string, so adding a mention un-muted all of them, and escalation mentions (`*Att:*`) un-muted the body mentions on every alert. The issue field `slackMentionTimes` replaces `lastSlackMention` and `lastSlackMentionTime`, which are migrated when the issue is next processed
- README section "Slack Mentions" documents the supported forms, translation, muting and limits
- Requires `github.com/slackmgr/types` v0.19.0

### Fixed
- Text over 2,800 characters could be split inside a Slack token, breaking mentions and links with spaces in their label (e.g. `<@U123|Jane Doe>`) across two blocks. The text is no longer split inside a token
- Responses of `users.info` and `users.lookupByEmail` are no longer logged in full at debug level, since they hold personal data (email addresses, phone numbers): only the user ID is logged
- Plain handles (`@jane`, `@here`, `@channel`, `@everyone`), which Slack converts to mentions itself, were not handled: they notified from fields other than the text (footer, author, host, fields), `@everyone` was not blocked, and they were never muted. Plain handles are now neutralized with an invisible word joiner after the `@` outside the alert text, `@everyone` is always neutralized, and plain handles in the text are muted like other mentions. Handles in code blocks and inline code (e.g. `@Override`) are not treated as mentions, since Slack does not resolve them there
- `<!everyone>` with a label (e.g. `<!everyone|everyone>`) was not blocked, and was posted as a live mention in the alert text
- Mentions with a label containing spaces (e.g. `<@U123|Jane Doe>`, `<!here|on call>`) were not removed from header, footer, author, host, fields, fallback text, resolved text and webhook status text, and were never muted in the alert text
- Special tokens that notify no one, such as `<!date^...>`, are no longer treated as mentions: they are left unchanged in all fields, and no longer affect mention muting
- Muted and removed mentions with a label are shown as the label (`<@U123|Jane Doe>` becomes *Jane Doe*)

## [0.37.0] - 2026-12-07

### Added
- Routing of alerts to single Slack users, as direct messages: `Server.WithRecipientResolver` sets a pluggable `types.RecipientResolver`, which resolves the new alert field `recipientKey` to a Slack user ID or email, and authorizes the caller. `slackChannelId` still wins; `recipientKey` wins over `routeKey`, which is the fallback when the key resolves to no one. Emails are looked up with `users.lookupByEmail`, and direct messages are opened with `conversations.open` (both cached)
- New rejection reasons `recipient_not_found`, `recipient_unavailable`, `recipient_resolver_failed` (HTTP 500) and `forbidden_recipient` (HTTP 403) in `alerts_rejected_total`
- `APIConfig.RecipientResolverTimeoutMs` (default 5000, 100–10,000): timeout of each recipient resolver call
- Metrics `recipient_resolutions_total{result}` and `recipient_resolution_duration_seconds`, with new dashboard panels "Recipient Resolutions by Result" and "Recipient Resolution Latency" in the Alert intake row
- The Prometheus webhook reads `recipientKey` from the `recipientKey` or `recipient_key` annotation or label
- In a direct message, the recipient is a channel admin: they can resolve, mute and terminate issues, and use webhooks for channel admins
- `manifest.json`: the bot scopes `im:history`, `im:read` and `im:write`, the App Home Messages tab, and the `reaction_added` and `reaction_removed` bot events (reactions in direct messages are not delivered as user events)

### Changed
- Issues in direct messages cannot be moved, and issues cannot be moved to direct messages: the move shortcut refuses, alerts routed to a direct message with an escalation `moveToChannel` are rejected with HTTP 400, and the manager ignores such escalation moves
- Per-channel metrics of direct messages use the `channel` label `direct_message` (the sum over all direct messages for `channel_open_issues`), also for `http_alerts_rate_limited_total` in the API. Dashboard descriptions of per-channel panels mention the label, and the Slack client cache panels have colors for `users.lookupByEmail` and `conversations.open`
- `restapi.SlackClient` has the new methods `LookupUserIDByEmail` and `OpenDirectMessage`
- The API reports a direct message with a deactivated user as archived
- Requires `github.com/slackmgr/types` v0.18.0

## [0.36.1] - 2026-12-03

### Fixed
- Issue posts no longer show link or media previews (unfurls). `unfurl_links` and `unfurl_media` are always sent as `false` when posting and updating issue posts

## [0.36.0] - 2026-12-02

### Added
- `GET /mappings/match` returns the `pattern` that matched: the exact value, prefix or regular expression of the rule, as listed in `GET /mappings` (the first one in the rule's list if several match). Omitted for catch-all matches

### Changed
- **Breaking:** `APISettings.MatchRule` returns a `*RuleMatch` (the rule, the match type and the matched pattern) and a bool, instead of the rule, the match type and a bool
- **Breaking:** `GET /mappings` returns the rule `description` as configured. An empty description no longer falls back to the rule name
- Requires `github.com/slackmgr/types` v0.17.0

## [0.35.0] - 2026-12-02

### Changed
- **Breaking:** the rule name in the `GET /mappings` response is `name` instead of `teamName`. `teamName` suggested the owner of the rule, which is now the separate `owner` field. Clients that read `teamName` must read `name` instead. The response is no longer described as compatible with the earlier Slack Manager API

## [0.34.0] - 2026-12-02

### Added
- `GET /mappings/match?routeKey=<key>[&alertType=<type>]`: returns the routing rule that alerts with the route key (and alert type) are routed by, as a `types.RouteMatch` (match type, rule name, description, owner, alert type, channel ID and name). It uses the same matching as alert routing, so other applications can determine the owner of a route key. No match is HTTP 200 with `matched: false`. Requires the `config:read` scope. Documented in the OpenAPI spec
- Optional `owner` field on routing rules (`RoutingRule.Owner`): free text, typically a team, with no default. Returned by `GET /mappings/match` and `GET /mappings`
- `APISettings.MatchRule`: like `Match`, but returns (a copy of) the matching rule and the kind of match

### Changed
- `GET /mappings` is no longer described as a legacy format: it is the regular way to list the routing rules, in a format compatible with the earlier Slack Manager API
- Requires `github.com/slackmgr/types` v0.16.0

### Fixed
- The route match cache of `APISettings.Match` had no size limit, so alerts with many distinct route keys or alert types grew it without bound until the settings were reloaded. It now holds at most `MaxRouteMatchCacheSize` (10000) entries, and evicts the oldest first
- Route match cache keys could collide: the key was the route key and alert type joined by `:`, so e.g. route key `a:b` with alert type `c` and route key `a` with alert type `b:c` shared a cached channel. The key is now a struct of both values
- `APISettings.Match` panicked on settings that were not initialized with `InitAndValidate` (a write to a nil map). It now matches without caching

## [0.33.1] - 2026-11-30

### Fixed
- Requests for an unknown path, or with a method the path does not support (e.g. `GET /alerts`), got an empty HTTP 200 instead of an error, so a client sending alerts to a wrong URL saw success while nothing was queued. The global handler timeout middleware turned Gin's default 404 into a 200. They now get HTTP 404 and HTTP 405 (with an `Allow` header), with the usual JSON error body. Tests now also serve requests through the full middleware stack of `Server.Run`

## [0.33.0] - 2026-11-30

### Added
- Optional redirect from `GET /` with `APIConfig.RootRedirectURL` (`rootRedirectUrl`): when set, `GET /` answers HTTP 302 to it, e.g. a web UI on the same host, so that the API's base URL can be opened in a browser. It is a path starting with a single `/` (not `/` itself) or an absolute http or https URL, checked by `APIConfig.Validate`. `GET /` needs no credentials. Without it, there is no route for `/` (HTTP 404), as before. Documented in the OpenAPI spec

### Changed
- Documented that channel access rules are checked when an alert is received: alerts for an issue that was moved out of an allowed channel still update it in its new channel (`config.AccessRule`, README, OpenAPI spec)

## [0.32.0] - 2026-11-24

### Changed
- Principal IDs from any authenticator must be non-empty, without leading or trailing whitespace, and at most `types.MaxClientLength` (100) characters; otherwise the request gets HTTP 401 (`invalid_credentials`). Before, client binding truncated long IDs, so that different principals could share a client
- API key IDs cannot contain `:`, which is reserved for the principal IDs of other authenticators (the `oidc` plugin prefixes its IDs with `oidc:`), so that access rules cannot confuse an OIDC client with an API key. `config.MaxAPIKeyIDLength` is now `types.MaxClientLength`, and counts characters instead of bytes
- Permissive mode: a request with an `Authorization` header that no authenticator accepts (e.g. an unsupported scheme, or a non-JWT bearer token with only OIDC enabled) gets HTTP 401 instead of being let through anonymously. Without permissive mode, such requests now count as `invalid_credentials` instead of `missing_credentials`
- `config.APISettings.ChannelAccessAllowed` allows nothing on uninitialized settings, and only allows principals without a matching rule when `DefaultChannelAccess` is exactly `allow` (fail closed)

### Fixed
- `Manager.UpdateSettings` (and `Manager.Run`) use a validated copy of the settings. Before, passing a struct that had been passed before, after changing it, applied nothing (e.g. a removed global admin kept admin rights)
- `Server.UpdateSettings` (and `Server.Run`) use a validated copy of the settings. Before, passing a struct that had been passed before, after changing it, applied nothing: a rotated or revoked API key kept working, and changed access rules were not normalized
- For authenticated requests, the channel and escalation `moveToChannel` values are validated (format, and the escalation count) before the channel authorization, with HTTP 400. Before, a forbidden but malformed `moveToChannel` was echoed in the HTTP 403 message and in the alert to `ErrorReportChannelID`, and custom `types.ChannelAuthorizer`s got unvalidated input
- Alerts to `ErrorReportChannelID` strip backticks, angle brackets (Slack mentions and links), `:status:` and newlines from the error and target, and truncate the error
- A `null` alert in the request (e.g. `[null]` or `{"alerts":[null]}`), or a `null` body, crashed the handler (HTTP 500). Null alerts now get HTTP 400

## [0.31.0] - 2026-11-24

### Added
- Optional authentication and authorization for the REST API, disabled by default (all endpoints stay open):
  - `Server.WithAPIKeyAuth()` enables built-in API keys, configured as SHA-256 hashes with scopes in `APISettings.APIKeys` (`config.APIKey`, `config.HashAPIKey`). Keys can be rotated and revoked at runtime with `Server.UpdateSettings`. Clients send a key as a bearer token or as the password of HTTP basic authentication
  - `Server.WithAuthenticator(types.Authenticator)` adds a custom authenticator (e.g. OIDC), tried after the API keys, and `Server.WithAuthorizer(types.Authorizer)` replaces the default scope check
  - When enabled, all endpoints except `GET /ping` and `GET /openapi.yaml` require a scope: `alerts:write`, `alerts:test` or `config:read` (`*` grants all). Missing or invalid credentials get HTTP 401, missing scopes HTTP 403, and authenticator or authorizer failures HTTP 500
  - `APIConfig.Auth.Permissive` (`config.AuthConfig`) lets requests without credentials through anonymously, for migrating clients without a hard cutover
  - The request log includes the `principal` of authenticated requests
- `http_auth_requests_total{result}` metric (`authenticated`, `anonymous`, `missing_credentials`, `invalid_credentials`, `forbidden`, `error`), registered when authentication is enabled. Dashboard: new "Authentication Results" and "Anonymous Requests (window total)" panels in the REST API row
- OpenAPI spec: `bearerAuth` and `basicAuth` security schemes, the scope of each operation in its security requirements, an Authentication section, and 401/403 responses for the protected operations. A contract test checks the documented scopes against the server
- Channel access rules for authenticated principals in the API settings: `APISettings.AccessRules` (`config.AccessRule`, matching principal IDs exactly, by prefix or `*`, and channel IDs or `*`) and `APISettings.DefaultChannelAccess` (`allow`, the default, or `deny`), evaluated by `APISettings.ChannelAccessAllowed`. The channel of each alert after routing and every escalation `moveToChannel` must be allowed, otherwise the request is rejected as a whole with HTTP 403. A custom authorizer implementing `types.ChannelAuthorizer` replaces the rules. Applies to `POST /alerts` (and aliases), `POST /prometheus-alert` and `POST /alerts-test`
- New `alerts_rejected_total` reasons `forbidden_channel` and `authorization_failed` (the dashboard panel description is updated)
- `APIConfig.Auth.ClientBinding` (`fill`, the default, `override` or `off`): sets the client of alerts from authenticated requests to the principal ID
- OpenAPI spec: channel restrictions and client binding are documented (Authentication section, 403 response, `client` field)
- README: the new `oidc` plugin (`github.com/slackmgr/plugins/oidc`) for OIDC/OAuth2 access token authentication

### Changed
- Bumped direct dependencies: `github.com/slack-go/slack` v0.36.0, `github.com/gin-contrib/timeout` v1.2.5, `github.com/eko/gocache/store/rediscluster/v4` v4.2.10, `github.com/pb33f/libopenapi` v0.44.0 and `github.com/pb33f/libopenapi-validator` v0.16.5 (test only). The minimum Go version is now 1.26.10, required by `gin-contrib/timeout` v1.2.5
- Bumped `github.com/slackmgr/types` to v0.15.0, which adds the authentication types (`types.Principal`, `types.Authenticator`, `types.Authorizer`, `types.ChannelAuthorizer`, scopes)

### Fixed
- Vulnerability GO-2026-6278 (weak random mask keys in `github.com/gorilla/websocket` v1.5.3, used by the Slack Socket Mode client): pinned `gorilla/websocket` to the fix commit `v1.5.4-0.20240701034025-d67f41855da4`, as no tagged release has it yet. Remove the pin when `slack-go` or `gorilla/websocket` releases a fixed version

## [0.30.0] - 2026-11-15

### Added
- OpenAPI 3.1 specification of the REST API in `restapi/openapi.yaml`, served at `GET /openapi.yaml` and exposed as `restapi.OpenAPISpec()`. `POST /alert` and `POST /slackalert[s]` are documented as deprecated aliases of `POST /alerts`
- Contract tests checking the spec against the registered routes, the JSON fields of the Go types (`types.Alert` and nested types, Prometheus webhook, responses), the server's alert validation and its responses, and Redocly CLI linting of the spec in CI
- `API docs` workflow publishing a Redoc API reference to GitHub Pages

### Changed
- Bumped `github.com/slackmgr/types` to v0.13.0: alerts written to the queue and database omit zero-valued fields
- The OpenAPI spec documents only the `alerts` array (`AlertBatch`) as the request body of `POST /alerts` and `POST /alerts/{slackChannelId}`, so that generated clients get a plain request type. The API still accepts a single alert or a root level array there; these forms stay documented on the deprecated aliases and `POST /alerts-test`
- The OpenAPI spec no longer lists empty strings in enums (`severity`, `buttonStyle`, `accessLevel`, `displayMode`, `hideButtons`). The API still accepts them, as described in the field descriptions
- `GET /openapi.yaml` adds a new `path` label value to `http_server_request_duration_seconds` (the dashboard panels group by path generically, so no dashboard change is needed)

### Fixed
- `GET /channels` returns `[]` instead of `null` before the managed channel list is loaded

## [0.29.1] - 2026-11-13

### Fixed
- Slack lookups (e.g. `conversations.info`) serve a stale cached value when the caller's context deadline passes, as they already did for rate limit and transient errors. Previously, a slow Slack response during a channel name lookup (5 second timeout) discarded the stale name
- A timed out Slack channel name lookup is logged at info level with a `channel_id` field, instead of as an error

## [0.29.0] - 2026-11-12

### Changed
- **Breaking:** `AlertRateLimiter.Take` is replaced by `TakeAll(ctx, counts map[string]int, limit)`, which takes the tokens of all channels of a request at once: either all, or none. Custom `AlertRateLimiter` implementations must be updated
- `POST /alert` validates all alerts and channels, encrypts webhook payloads and checks the rate limits of all channels before queuing any alert. A request is rate limited as a whole: previously, the alerts for some channels could be queued before another channel was rate limited, so that a client retrying the 429 duplicated them. `Retry-After` is the wait until all channels have enough tokens. `http_alerts_rate_limited_total` is incremented for each channel with too few tokens
- `RedisAlertRateLimiter` checks all channels of a request with one Lua script call. Its keys are now `<keyPrefix>{alert-rate-limit}:<channel>` (with a hash tag, so that the script works on Redis Cluster). The buckets start full once after the upgrade, and the old keys expire on their own

## [0.28.0] - 2026-11-12

### Added
- `RateLimit-Policy` header (IETF `draft-ietf-httpapi-ratelimit-headers-11`) on `POST /alert` responses that carry the `RateLimit-*` headers, describing the per-channel quota as `"channel";q=<quota>;w=<window seconds>`, where `q/w` is the refill rate

### Changed
- HTTP 429 (rate limited) responses are no longer reported to the error report channel (`ErrorReportChannelID`)

## [0.27.0] - 2026-11-12

### Added
- `restapi.AlertRateLimiter` interface and `Server.WithAlertRateLimiter`, to replace the per-channel alert rate limiter
- `restapi.RedisAlertRateLimiter`: Redis-backed alert rate limiter shared by all API instances, so `rateLimitPerAlertChannel` is the total cap per channel regardless of the number of instances. If Redis is unavailable, alerts are allowed (fail open)
- `http_alert_rate_limiter_errors_total` metric, counting failed rate limit checks. Shown in the new "Alert Rate Limiter Errors (fail open)" panel in the REST API row of the Grafana dashboard

### Changed
- The default in-process alert rate limiter is now the exported `restapi.LocalAlertRateLimiter`. The `RateLimit-*` headers are computed from the same atomic check that takes the tokens

### Fixed
- The in-process alert rate limiter kept a limiter for every channel that ever received an alert, for the lifetime of the process. Limiters of idle channels are now removed once their bucket is full again

## [0.26.2] - 2026-11-11

### Fixed
- Reactions (added and removed) on Slack posts created by another user or app (e.g. a legacy Slack Manager app) are now ignored. Previously, a terminate reaction on such a post fell back to `chat.delete`, which failed with `cant_delete_message` and counted as a Slack API error

## [0.26.1] - 2026-11-09

### Fixed
- Client error alerts posted by the API to the error report channel were recorded in insights with the client `unknown`. They now get the client `slackmgr-api` (`restapi.ClientErrorReportClient`)
- Slack SDK log messages were passed as a format string to the logger, garbling messages containing `%`
- Invalid `%w` directive in the alert marshal error log

### Changed
- golangci-lint now checks format strings in calls to `types.Logger` `Debugf`, `Infof` and `Errorf`

## [0.26.0] - 2026-11-06

### Added
- `insights.Service.AlertingIssuesSeries`: alerting issues (open, neither resolved nor info) over time per channel, from channel snapshots. Works like `OpenIssuesSeries`, which counts alerting and resolved issues

## [0.25.0] - 2026-11-06

### Added
- `fire_and_forget_alerts_total{channel}` metric: fire-and-forget notifications (alerts with follow-up disabled, including every new info alert)
- Insights `alert.fire_and_forget` event, recorded for fire-and-forget notifications, and `insights.AlertSummary.FireAndForget` (included in `Accepted`)
- Dashboard: "Fire-and-Forget Notifications by Channel" panel in the Alert & Issue Flow row

### Changed
- Fire-and-forget notifications are no longer counted as issues anywhere. They are excluded from `channel_open_issues`, `issues_created_total` and `issues_archived_total`, no longer record `alert.new_issue`, `issue.created` or `issue.archived` insights events, and are excluded from channel snapshots (`open`, `alerting` etc.), `OpenIssuesSeries` and `CurrentState`. `ChannelProcessingState.OpenIssues` no longer counts them
- Dashboard: descriptions of the open issues and issue lifecycle panels state that fire-and-forget notifications are not counted. Version 9
- Bump `github.com/slackmgr/types` to v0.12.0 (adds `InsightsEventAlertFireAndForget`, deprecates `InsightsReasonFireAndForget`)

### Fixed
- A fire-and-forget issue with escalation rules could be escalated (and moved) if its archiving was delayed, e.g. by a pending Slack post. Fire-and-forget issues are never escalated

## [0.24.0] - 2026-11-05

### Added
- Insights events built from an alert or issue (manager alert and issue events, and the API intake events `alert.queued`, `alert.filtered` and `alert.rejected`) carry the effective client of the alert (`types.Alert.EffectiveClient`: `Client`, else `Username`, else `unknown`). For issues, the last alert is used
- `insights.OpenIssue.Client` (effective client of the last alert) and `insights.OpenIssue.Username`
- `insights.Filter.Clients` and `insights.CurrentStateQuery.Clients`: optional filters by effective client. Empty means all clients. `OpenIssuesSeries` rejects a clients filter, because channel snapshots have no client
- Prometheus webhook: the alert client is read from the `slackmgr_client` (or `slackmgrClient`) annotation, then label. A plain `client` key is not used, since it is a common metric label
- `manager.SlackCommandClient` (`"slack"`): the client of issues created from Slack with the create issue command, so that they are not grouped under the Slack user's name

### Changed
- An alert without client and username gets the client `unknown` in the manager before the default post username is applied, so the Slack Manager bot persona is never used as a client and API and manager events agree
- The current state cache key includes the clients filter, and is JSON encoded so that separators in channel IDs or client names cannot make two queries share a cache entry
- Bump `github.com/slackmgr/types` to v0.11.0 (adds `Alert.Client`, `Alert.EffectiveClient` and the client insights field, filter and dimension)

## [0.23.1] - 2026-11-04

### Fixed
- Per-channel metrics no longer use the channel ID as their `channel` label (until the next restart) when the channel name cannot be resolved at startup, e.g. while `conversations.info` is rate limited. While the name is unknown, the channel's per-channel metrics are held in memory and emitted under the name at the first successful lookup (retried once per minute), so no channel ID series is created. If the name is still unknown after 5 minutes, the channel ID is used as label until the name is resolved; then the label switches to the name and `channel_open_issues` is set to 0 under the channel ID
- `channel_open_issues` could stay at a stale value with multiple manager instances: an instance whose processing run was skipped (because another instance had just processed the channel) kept its own last value, and an instance that found the channel empty after another instance archived the last issues did not reset it. Since the dashboard takes the max over instances, channels could show open issues after all were archived. Skipped runs now take over the count persisted by the other instance, and an empty channel sets the gauge to 0
- Insights `alert.rejected` and `alert.filtered` events no longer use an unverified `slackChannelId` value as `ChannelID`. A channel name the API cannot map to an ID (e.g. a new or renamed channel, before the managed channel list is refreshed), a channel Slack does not find, or a value not in channel ID format is recorded in `Detail`, with an empty `ChannelID`
- Insights `channel_stats` events carry the channel name once it is known, instead of the channel ID for channel managers created before the name was resolved

### Changed
- The channel name is looked up by the channel manager goroutine when it starts, instead of by the coordinator when the channel manager is created, so a slow lookup (up to 5 seconds) no longer delays alert routing for all channels
- Per-channel metric series appear at `/metrics` once the channel name is known (at the latest after 5 minutes), instead of when the channel manager is created
- README: fixed the quick start example

## [0.23.0] - 2026-11-04

### Added
- `SlackClientConfig.ChannelInfoCacheTTLSeconds` (default 300, range 10–86400) and `SlackClientConfig.ChannelNotFoundCacheTTLSeconds` (default 60, range 1–3600): how long `conversations.info` results and `channel_not_found` results are cached. Zero means the default
- `APIConfig.ChannelInfoRefreshIntervalSeconds` (default 300, range 10–3600): how often the API refreshes the info of recently used channels. Validation fails if it is longer than the API's channel info cache TTL. Zero means the default
- Per-method Slack rate limit backoff: a 429 records the method's deadline in the cache store (`<cacheKeyPrefix>rate-limit-gate:<method>`), shared by the API and all Manager instances when they use the same Redis cache store and key prefix. Calls to non-write methods wait for the backoff, or fail fast if it ends after their deadline or retry budget
- Cached Slack lookups (channel info, user info, channel members, user group members) serve the last known value while the method is rate limited, or when the call fails with a rate limit or transient error. Stale values are kept for 24 hours (channel and user info) or 1 hour (memberships)
- Metrics `slack_api_rate_limited_total` (by `slack_action` and `rate_limit_group`) and `slack_api_backoff_total` (by `slack_action` and `outcome`), and the `stale` result value for `slack_client_cache_requests_total`
- Dashboard panels "Slack 429s by Method", "Per-Method Backoff Outcomes" and "Stale Lookups Served" in the Slack API Health row

### Changed
- Only 429s on write methods (`chat.postMessage`, `chat.update`, `chat.delete`) signal the global rate limit gate and pause all channel processing. 429s on all other methods (`rate_limit_group` `other`, e.g. `conversations.info`, `chat.postEphemeral`) only back off the method itself, so a rate limited lookup no longer delays posts and updates in every channel
- Channel info is cached for 5 minutes (plus up to 20% jitter) by default, instead of 10–20 seconds, and `channel_not_found` for 60 seconds instead of 10–20 seconds
- The API refreshes channel info every 5 minutes by default, instead of every 30 seconds
- Channel managers keep the channel name in memory and look it up at most once per channel info cache TTL, instead of on every alert and every issue processing run. Channel name lookups (also when a channel manager is created) time out after 5 seconds
- Slack lookup cache entries use new keys (`v2:` prefix) with an envelope that supports stale values. During a rolling upgrade, older versions do not share the lookup cache with this version
- A 429 is recorded (in the gate or method backoff) also when it is not retried, e.g. on the last attempt
- `slack_api_rate_limit_duration_seconds` is labelled by `slack_action`
- `channel_not_found` from `conversations.members` and `no_such_subteam` from `usergroups.users.list` are cached, instead of calling Slack again on every lookup
- Dashboard: updated descriptions of the cache hit ratio, rate limit gate and Retry-After panels

### Fixed
- A failed channel name lookup (e.g. a rate limit) no longer blanks the Slack channel name on open issues; the last known name is kept
- A failed channel in the API's background channel info refresh no longer cancels the refresh of the other channels

## [0.22.0] - 2026-11-03

### Added
- `MinThrottleDurationSeconds` manager setting (default 10): the initial throttle window for content changes of a Slack post (see "Post Update Throttling" in the README)

### Changed
- Slack post update throttling is based on what changed in the post, rather than on the number of open issues in the channel and the issue alert count. Significant changes (status, severity, header, buttons, user actions) are never throttled. Content changes (text, fields, links etc.) are shown immediately unless the content changed recently, and then back off from `MinThrottleDurationSeconds` up to `MaxThrottleDurationSeconds` while the content keeps changing. Updates that only refresh the footer statistics (last alert time and alert count) are sent at most once per `MaxThrottleDurationSeconds`. Throttling now also applies in channels with few open issues, where a single noisy issue could previously exceed the Slack rate limit for post updates
- The "Throttle Slack post" log message is logged at debug level, with the throttle tier as `throttle_tier`

### Deprecated
- `MinIssueCountForThrottle` manager setting. It is ignored, and no longer validated

### Fixed
- Severity changes (e.g. warning to error) with an unchanged header and text are no longer throttled

## [0.21.2] - 2026-11-03

### Fixed
- An alert that clears a webhook post-click state (pending or shown) now updates the Slack post immediately, instead of being throttled. Receiving systems that re-send the alert right after answering a webhook click previously left the post unchanged for up to `MaxThrottleDurationSeconds` on busy issues, with no feedback to the user

## [0.21.1] - 2026-11-03

### Changed
- Bump `github.com/slackmgr/types` to v0.10.1

### Fixed
- Webhook text inputs with `minLength` 0 are now optional in the Slack modal. Previously Slack always required a value, since the input block was never marked optional

## [0.21.0] - 2026-11-03

### Added
- `ManagerConfig.WebhookTimeoutSeconds`: per-request timeout of the built-in HTTP webhook handler (default 5, range 1–15; zero or negative is set to the default). Registered with `SetManagerConfigDefaults`

### Changed
- The default HTTP webhook timeout is increased from 3 to 5 seconds
- `HTTPWebhookHandler.WithRequestTimeout` clamps the timeout to 1–15 seconds
- The default HTTP webhook handler is created once per manager, instead of once per channel

### Fixed
- The built-in HTTP webhook handler is now always available as a fallback (evaluated last). Previously it was only used when no webhook handlers were registered, so registering e.g. the `sqs` or `pubsub` handler broke delivery to `http://`/`https://` targets unless an `HTTPWebhookHandler` was registered as well

## [0.20.0] - 2026-11-03

### Added
- Webhook feedback from the receiving system: the HTTP webhook handler reads a `types.WebhookResponse` body (`{"slackManagerResult": {"message": "..."}}`, `application/json`, max 16 KiB; other bodies are ignored). On 2xx, the message is shown to the clicking user with the *sent* status; on 4xx with a result body, the request is reported as *rejected* with the message instead of the generic failure reason. Messages are shown in the status dialog, or in an ephemeral message (now also on success, but only when there is a message)
- `manager.WebhookResultHandler`: optional interface for synchronous webhook handlers that return a `*types.WebhookResult`. Implemented by `HTTPWebhookHandler` (`HandleWebhookWithResult`). Existing `WebhookHandler` implementations are unaffected
- `manager.WebhookRejectedError`: returned (wrapped) for rejected requests, with an optional message for the user. Unwraps to `WebhookHTTPError` when it has a status code
- Post-click state from the receiving system: a 2xx result can include `afterClick`, which overrides the webhook's own `AfterClick` for the click. It also works for webhooks without `AfterClick`; the state is then applied only if no alert was received since the click (5 second margin for clock skew) and no newer click is pending or shown. The `webhook_result` command carries it (`afterClick` field), and is now also sent for such clicks

### Changed
- Bumped `github.com/slackmgr/types` to v0.10.0
- `HTTPWebhookHandler` reads at most 16 KiB of each response body (previously the full body was read)

## [0.19.0] - 2026-11-03

### Added
- Webhook post-click state (`types.Webhook.AfterClick`): when a webhook is delivered, the Slack post hides the configured buttons and shows a status line (optional status text, button, user, time). Any alert for the issue clears it, even an ignored one. If no alert arrives within `ResetAfterSeconds` (default 5 minutes), the buttons are shown again with a note that no update was received. Failed deliveries don't change the post
- Internal `webhook_result` command: for webhooks with `AfterClick`, the manager sends the webhook result back through the command queue, so the post-click state is applied under the channel lock. Such clicks produce two command queue messages
- Issue fields `pendingPostClick` and `postClick` (omitted when empty)
- Grafana dashboard: color for the `webhook_result` action in "Commands Processed by Action"

### Changed
- Bumped `github.com/slackmgr/types` to v0.9.0
- Webhook failures caused by the target (non-2xx response, timeout, network error) are logged at info level instead of error. The user is already informed in Slack. Other webhook failures (e.g. custom handler errors) are still logged at error level

### Fixed
- Duplicate field keys in log lines (e.g. `channel_id` three times in "Handle issue webhook" and "Issue created"), which produced ambiguous JSON. The logger injected into `manager.New` and `restapi.New` is now wrapped so that each key appears once per line, with the most recently added value

## [0.18.0] - 2026-11-02

### Added
- Webhook delivery feedback for the user who clicked a webhook button. With a confirmation dialog, the dialog stays open after submission and shows the status: sending, then sent or failed with a reason. If the dialog is closed before the outcome is known, failures are reported in an ephemeral message (successes are not). Without a confirmation dialog, only failures are reported, in an ephemeral message. Failure reasons are user-friendly categories (timeout, unreachable, HTTP status code, issue no longer active, button no longer available, configuration error) and never include the target URL
- `manager.WebhookHTTPError` (with `StatusCode`), returned (wrapped) by `HTTPWebhookHandler` for non-2xx responses. Custom webhook handlers can return it to include the HTTP status code in the failure reason shown to the user
- Grafana dashboard: pending Slack posts panels (`slack_pending_posts_total` by result, pending and duplicate-deleted window totals) and an HTTP requests in flight panel (`http_server_requests_in_flight`)
- Grafana dashboard: "Metrics prefix" variable (default `slackmgr_`), so the dashboard works with a custom `MetricsPrefix`. Previously all queries hard-coded `slackmgr_`
- Grafana dashboard: distinct, explicit colors for every series in panels with known label values (e.g. Slack posts `updated` and `failed` had the same color). Red and pink are reserved for errors. HTTP Error Rate is colored by path, with 4xx dashed
- README section on metrics and the Grafana dashboard
- CLAUDE.md: metric changes must include the matching dashboard changes

### Changed
- Webhook HTTP failure errors now wrap `WebhookHTTPError`, so the message changed from `...failed with status code N` to `...failed: webhook target responded with HTTP status code N`

### Fixed
- Webhook dispatch failures (Slack user lookup or command queue send) after a button click were only logged, leaving the user without feedback. The user is now informed. The confirmation dialog submission is also always acknowledged, and the user lookup no longer risks exceeding Slack's 3 second acknowledgement deadline
- Webhook handling log entries were missing the issue and command fields

## [0.17.0] - 2026-10-30

### Added
- Duplicate Slack post prevention: when creating a post fails with an unknown outcome (timeout, HTTP 5xx, `fatal_error`, `internal_error`), the post is no longer retried. The issue is marked as pending (new `slackPostPendingSince` field in the stored issue JSON), and the post is looked up in the channel history before a new one is created. Found posts are adopted, and duplicates deleted (always hard-deleted, even with thread replies). Issues with a pending post are not archived, and their post is not deleted (e.g. for escalation mentions) nor the issue moved, until it is resolved. Channel history reads are shared by all pending posts in a channel (cached for 10 seconds, failed reads retried after 30 seconds). A read that fails because the channel has too many messages since the start of the lookup window only blocks lookups with the same or a longer window, so that one old pending post does not block newer ones
- Write-ahead save of issues before their Slack post is created, so that a post created right before a crash is adopted rather than posted again. The pending time of a write-ahead covers the max Slack call duration (HTTP timeout plus the larger retry budget), so the post is not assumed missing while the call is still running. Moved issues are now moved in the database (with a write-ahead pending post) before the post in the target channel is created, so that the target channel does not create a post of its own if the target channel lock expires during the move. If the database move fails, the issue is restored to the source channel. Once the issue is moved in the database, the move succeeds even if the final save fails
- Issue posts carry message metadata (event type `slackmgr_issue`, or `slackmgr_issue_deleted` for soft-deleted posts, with the issue ID as payload). Metadata is visible to all users and apps in the workspace
- `slack_pending_posts_total{result}` metric: Slack posts with unknown outcome, and how they were resolved (`pending`, `adopted`, `not_found`, `expired`, `lookup_failed`, `duplicate_deleted`). `lookup_failed` is counted once per failed channel history read
- API rejects alerts to read-only channels with `400` and reason `channel_read_only` (`alerts_rejected_total`). New `ChannelInfo.ChannelIsReadOnly` field

### Fixed
- More permanent Slack errors are handled per issue instead of failing on every channel update cycle:
  - Channel unavailable (issue marked with an invalid-channel post ID): `is_inactive` (frozen or inactive channel), `invalid_channel_id`, `restricted_action`, `restricted_action_read_only_channel`, `restricted_action_thread_only_channel`, `ekm_access_denied`
  - Message can no longer be edited (a new post is created): `edit_window_closed`
  - Invalid message content (issue marked as invalid blocks): `invalid_blocks_format`, `msg_blocks_too_long`, `msg_too_long`, `too_many_attachments`, `attachment_payload_limit_exceeded`, `block_mismatch`, `no_text`
- Slack `update_failed` errors are retried as transient
- A failed Slack post create, update or delete for one issue no longer blocks the remaining issues in the channel update cycle. The cycle is only cut short for errors that affect all Slack calls: cancelled context, exhausted rate limit or transient error retries, and authentication errors (`not_authed`, `invalid_auth`, `account_inactive`, `token_revoked`, `token_expired`, `missing_scope`), as well as failed database saves before creating a post. Failed channel history reads for pending posts (including those made when deleting a pending post) do not cut the cycle short for rate limit, transient or `missing_scope` errors. All errors from the cycle are returned together
- Data race in the channel update cycle, where concurrent Slack post deletes changed issue state read by the re-ordering check

### Removed
- Dry run mode (`SlackClientConfig.DryRun`). It only suppressed some Slack calls (e.g. new issues were still posted), and left issues in an inconsistent state. The field is deprecated, and config validation fails if it is `true`, so that existing configurations do not silently start posting. Use a test channel or workspace instead

## [0.16.0] - 2026-10-21

### Added
- Insights: an optional, queryable history of what the Slack Manager does, for dashboards. Requires `github.com/slackmgr/types` v0.8.0
  - The manager records insights events (alert outcomes, issue lifecycle, commands, webhooks, Slack posts, and channel snapshots, one per channel and interval across all instances) when an insights sink is available, discovered from the database (`types.InsightsSinkProvider`) or set with `Manager.WithInsightsSink`. Recording is asynchronous and isolated: non-blocking enqueue into a bounded buffer, batched writes on a background goroutine, contained errors and panics, backoff, and a hard shutdown flush deadline
  - `ManagerConfig.Insights` and `APIConfig.Insights` (`config.InsightsConfig`) to tune or disable recording
  - `Server.WithInsightsSink`: optional recording of alert intake events (queued, filtered, rejected) in the API server
  - New `insights` package: `Recorder`, and `Service` with `Summary`, `Series`, `OpenIssuesSeries`, `Breakdown`, `CurrentState`, `Lifecycle`, `Flapping`, `MoveFlows`, `IssueTimeline` and `Events`. Queries that would exceed `types.MaxInsightsRows` groups (e.g. a long, fine-grained per-channel `Series`) fail with `types.ErrInsightsTooManyRows` instead of returning truncated series
  - Metrics `insights_events_written_total`, `insights_events_dropped_total{reason}`, `insights_write_duration_seconds` and `insights_buffer_size`
- `slack_posts_total{result}` metric: Slack post operations for issues (`created`, `updated`, `deleted`, `throttled`, `failed`)
- Issues track `firstInvestigatedAt` and `reopenCount` (new fields in the stored issue JSON)
- Grafana dashboard: alert intake, Slack posts and insights recorder panels
- `alerts_resolved_without_issue_total{channel}` metric: resolved alerts that the manager ignored because no open issue existed for the correlation ID (issue follow-up enabled). These alerts are still saved and acked as successful, but previously only produced a log line
- `alerts_rejected_total{reason}` metric (API): alerts rejected before queuing, by reason (`invalid_body`, `empty_request`, `validation`, `no_route`, `too_many_in_request`, `channel_lookup_failed`, `channel_not_found`, `channel_archived`, `not_in_channel`, `too_many_users`, `rate_limited`, `missing_encryption_key`, `encryption_failed`, `queue_error`). When a request fails, every alert in it that was not yet queued counts. Covers both HTTP endpoints and raw alert queue consumers
- `alerts_filtered_total{reason}` metric (API): valid alerts discarded because they matched an `ignoreIfTextContains` term

### Changed
- Bump `github.com/slackmgr/types` to v0.8.0
- Internal: the `models` package moved from `manager/internal/models` to `internal/models` (no public API change)

### Fixed
- An issue is now considered resolved from its resolve time (inclusive). Previously `IsResolved` was false until the clock advanced past the resolve time, so an issue could briefly appear unresolved right after an explicit resolve
- The manager now acks queue messages that cannot be unmarshalled, and counts them as `queue_messages_processed_total{result="unreadable"}`. Previously they were neither acked nor nacked. With Redis Streams this held the channel's stream lock until it expired, and because pending messages are reclaimed before new ones, a single unreadable message could stall all later alerts for that channel indefinitely. Note for SQS: unreadable messages are no longer redelivered and therefore no longer end up in a dead-letter queue; they are logged (with the error), counted and recorded as `alert.dropped/unreadable` insights events instead
- A failure to save the alert record after its issue has been saved no longer nacks the alert. The error is logged and the alert is acked. Previously the redelivered alert was ignored as not newer by the already updated issue

## [0.15.0] - 2026-10-21

### Added
- `ManagerConfig.EnableLegacyFeatures` (default `false`): compatibility mode for clients built against the legacy Slack Manager. When enabled, the manager uses the deprecated `Alert.DeletionDelaySeconds` as the archiving delay when `ArchivingDelaySeconds` is not set, and populates the deprecated `WebhookCallback.Input` (JSON `input`) with a copy of `PlainTextInput`
- `POST /slackalert[/:slackChannelId]` and `POST /slackalerts[/:slackChannelId]`: deprecated aliases for the alert endpoints, kept for legacy clients

### Changed
- Bump `github.com/slackmgr/types` to v0.7.1 and update all direct dependencies, including `github.com/slack-go/slack` v0.30.1, `github.com/bsm/redislock` v0.10.0, `github.com/redis/go-redis/v9` v9.23.0, `github.com/eko/gocache/lib/v4` v4.4.0 and `github.com/stretchr/testify` v1.12.1
- `RedisChannelLocker.Obtain` now returns transient Redis errors as-is instead of `ErrChannelLockUnavailable` (behaviour change in `redislock` v0.10.0), so Redis outages are logged as errors rather than as lock contention
- CI and code scanning workflows read the Go version (major.minor) from `go.mod` and install the latest patch release (`check-latest: true`), so all jobs, including both govulncheck runs, use the same Go version. Previously CI ran exactly Go 1.26.0, and govulncheck failed on standard library vulnerabilities fixed in later patches
- README: Go requirement corrected to 1.26+
- `GET /mappings` now returns the legacy format, extended with `alertType`: `{"rules":[{"teamName","description","alertType","equals","hasPrefix","matchesRegex","channel","matchAll"}]}` instead of a bare array of routing rules (**breaking** for consumers of the previous format). An empty description falls back to the rule name

### Fixed
- Route keys and channel IDs with leading/trailing whitespace are now trimmed before routing and channel name mapping. Previously such alerts failed to match their routing rule or channel name
- Channel names in escalation `moveToChannel` are now mapped to channel IDs by the API. Previously they were uppercased by `Alert.Clean()` and silently ignored by the manager

## [0.14.0] - 2026-10-20

### Changed
- Update GitHub Actions to latest versions (`actions/checkout` v7.0.1, `actions/setup-go` v7.0.0, `github/codeql-action` v4.39.0, `golangci/golangci-lint-action` v9.3.0)
- Minimum Go version is now 1.26 (required by `golang.org/x/net` v0.60.0)
- Bump `golang.org/x/net` to v0.60.0 and `github.com/quic-go/quic-go` to v0.59.1 (security fixes)
- Prometheus webhooks no longer map the `failOnRateLimitError` label/annotation to the deprecated, unused `Alert.FailOnRateLimitError` field

### Fixed
- Data race in `restapi.Server.UpdateSettings`: API settings are now swapped atomically, so hot-reloading is safe while requests are being routed

## [0.13.0] - 2026-06-19

### Changed
- `POST /alert` now returns `400 Bad Request` (instead of `204 No Content`) when the request body is an empty alert array (`[]`), matching the `/prometheus-alert` handling of an empty alert list

### Fixed
- Six-figure alert counts no longer render as a hex color in the Slack footer

## [0.12.7] - 2026-05-11

### Added
- Support for `Webhook.SkipConfirmationDialog`: when true, clicking the webhook button dispatches the webhook command immediately instead of opening a confirmation modal
- Debounce on rapid webhook button clicks: repeated clicks on the same webhook within 2 seconds are ignored to prevent accidental double-triggering

### Changed
- Bump `github.com/slackmgr/types` to v0.6.0 (adds `Webhook.SkipConfirmationDialog`)
- Default webhook confirmation header no longer includes the webhook URL

## [0.12.6] - 2026-05-08

### Changed
- Bump `github.com/slackmgr/types` to v0.5.2 (`Alert.ValidateWebhooks()` no longer rejects `WebhookPlainTextInput.InitialValue` when shorter than `MinLength`)

## [0.12.5] - 2026-05-07

### Fixed
- `debugGetAlertChannelOrRouteKey` no longer panics with a nil pointer dereference when `writeErrorResponse` is called with a nil alert (e.g. empty POST body to `/alert(s)`) and `ErrorReportChannelID` is configured

## [0.12.4] - 2026-05-07

### Changed
- Bump `github.com/slackmgr/types` to v0.5.1 (godoc fixes on `Webhook` fields; `Clean()` now defaults empty `ButtonStyle` to `WebhookButtonStyleDefault` and empty `AccessLevel` to `WebhookAccessLevelGlobalAdmins`)
- `getWebhookButtons`: stop mutating `hook.ButtonStyle`; map `WebhookButtonStyleDefault` and invalid values to the empty Slack-API style locally

## [0.12.3] - 2026-05-06

### Changed
- Rename `WebhookCommandParams.Input` to `PlainTextInput` (JSON tag `"input"` → `"plainTextInput"`) for consistency with `types.WebhookCallback`
- Bump `github.com/slackmgr/types` to v0.5.0
- Add `goconst` to golangci-lint configuration

## [0.12.2] - 2026-04-24

### Changed
- DB cache metric operation names extracted into constants (`metricOperationSaveIssue`, `metricOperationFindMoveMapping`, `metricOperationFindProcessingState`)

## [0.12.1] - 2026-04-23

### Changed
- Grafana dashboard queries now aggregate across instances with `sum by (label)` / `max by (channel)` to prevent duplicate series in multi-pod deployments
- Metric `channel` labels now use the human-readable Slack channel name instead of the channel ID; falls back to the channel ID if the name cannot be resolved. `ChannelInfo` in `restapi` gains a `Name` field populated from the Slack API

## [0.12.0] - 2026-04-23

### Added
- Six new Prometheus metrics: `slack_api_call_duration_seconds` histogram (p50/p95/p99 latency per Slack API method), `alerts_grouped_total` (alerts added to an existing open issue), `alerts_ignored_total` (alerts absorbed as duplicates), `commands_processed_total` (commands by action type), `socket_mode_events_total` (incoming Socket Mode events by type), `http_alerts_rate_limited_total` (alert requests rejected by the per-channel rate limiter)
- Grafana dashboard (`dashboards/slackmgr.json`) covering all metrics across seven sections: Overview, Alert & Issue Flow, Open Issues & State, Slack API Health, Queue Processing, Lock Contention & DB Cache, REST API

### Fixed
- `commands_processed_total` is now incremented in `processCmd` (after `execCmd` returns) rather than mid-way through `execCmd`, ensuring exactly one increment per dispatched command regardless of which internal error path was taken
- `issue_hash` DB cache hit ratio was always zero: `LoadOpenIssuesInChannel` was seeding the cache with raw DB JSON, which PostgreSQL JSONB normalises into a different key order than Go's marshaler produces, causing every hash comparison to fail; the cache is now seeded solely by `SaveIssues` using Go's canonical JSON

### Removed
- `slack_api_calls_total` counter removed; call rate is now derivable from the `slack_api_call_duration_seconds` histogram `_count` suffix

## [0.11.1] - 2026-04-22

### Fixed
- `http: Server closed` no longer logged as an error on graceful shutdown; `ErrServerClosed` is now treated as a clean exit from the HTTP server goroutine

## [0.11.0] - 2026-04-21

### Changed
- Slack API retry logic simplified: only explicitly transient errors (`internal_error`, `fatal_error`, `service_unavailable`, `request_timeout`, HTTP timeouts, and errors implementing `Retryable() bool`) are retried; all other errors fail immediately instead of going through a separate "fatal" retry path
- Slack error metric label (`slack_api_errors_total`) now uses the Slack error code string directly (e.g. `channel_not_found`, `internal_error`) instead of collapsing errors into broad categories, giving better observability
- Slack error constants renamed from `SlackFooError` to `SlackErrFoo` (e.g. `SlackChannelNotFoundError` → `SlackErrChannelNotFound`) for consistency with Go naming conventions

### Fixed
- Jitter (up to 500ms) added to all retry backoff delays (rate limit, transient) to prevent concurrent goroutines from retrying in lockstep

### Removed
- `MaxAttemptsForFatalError` and `MaxFatalErrorWaitTimeSeconds` fields removed from `config.SlackClientConfig`; the fatal retry path no longer exists

## [0.10.1] - 2026-04-14

### Changed

- Bump `github.com/slackmgr/types` dependency to v0.4.1

## [0.10.0] - 2026-04-08

### Changed
- Socket mode handler extracted into dedicated `socket_mode_handler.go` and `socket_mode_client.go`; `SocketModeHandlerFunc` signature simplified to `func(context.Context, *socketmode.Event)` with the `SocketModeClient` stored on each controller struct instead of passed per-call
- `SocketModeClient` interface gains `AckWithPayload` and `AckWithFieldErrorMsg` as first-class methods (previously package-level helpers)
- `views.IssueDetailsAssets` and internal `formatTimestamp` now use the package-level `config.Location()` instead of accepting a `*config.ManagerConfig` parameter
- `config.Location()` global is now race-safe via `atomic.Pointer`

### Removed
- Info channel concept removed

## [0.9.3] - 2026-04-07

### Fixed
- Slack message text blocks are now cut at natural break points (newlines, then spaces) instead of at arbitrary character positions, producing cleaner truncated messages

## [0.9.2] - 2026-03-30

### Fixed
- `duration` log field in `logAlerts` now passed as `time.Duration` instead of a pre-formatted string, giving structured logging backends a typed value

## [0.9.1] - 2026-03-23

### Changed
- `restapi.ServerHooks` renamed to `restapi.Hooks` for consistency with `manager.Hooks`
- `restapi.Hooks.OnStartup` doc comment updated to indicate it should also enable a liveness probe

## [0.9.0] - 2026-03-23

### Added
- `manager.Hooks` struct with `OnStartup` and `OnShutdown` callbacks; register via `Manager.WithHooks` for Kubernetes startup and liveness probe support
- `restapi.ServerHooks` struct with `OnStartup`, `OnReady`, `OnNotReady`, and `OnShutdown` callbacks; register via `Server.WithHooks` for Kubernetes startup, readiness, and liveness probe support
- `APIConfig.ShutdownTimeoutMs` — configurable HTTP server graceful shutdown timeout (default 3000 ms, range 500–30,000 ms); registered in `SetAPIConfigDefaults` for Viper users

### Changed
- HTTP server now uses `srv.Shutdown` instead of `srv.Close` on context cancellation, allowing in-flight requests to complete within the configured `ShutdownTimeoutMs` deadline
- `Server.Run` now uses `net.ListenConfig.Listen` instead of `net.Listen` so port binding respects context cancellation
- Raw alert consumer loop replaced with a `select` on both `queueCh` and `ctx.Done()`, ensuring the goroutine exits on context cancellation regardless of whether the consumer closes the channel

## [0.8.0] - 2026-03-23

### Added
- `DefaultsSetter` interface and `SetManagerConfigDefaults` / `SetAPIConfigDefaults` functions; call before `viper.Unmarshal` to register all non-zero config defaults so fields absent from the config file retain their defaults. The interface is satisfied by `*viper.Viper` via duck typing — no Viper import required in this module
- `config.DefaultLocation` constant (`"UTC"`)
- `GetLocation() *time.Location` method on `ManagerConfig`; result is cached after `Validate()` to avoid repeated filesystem I/O for timezone data
- `mapstructure` struct tags on all exported fields in `APIConfig`, `RateLimitConfig`, `ManagerConfig`, `SlackClientConfig`, `APISettings`, `RoutingRule`, `ManagerSettings`, and all nested settings types; required for correct `viper.Unmarshal` behaviour

### Changed
- **Breaking**: `ManagerConfig.Location` field type changed from `*time.Location` to `string` (IANA timezone name, e.g. `"UTC"`, `"America/New_York"`); use `GetLocation()` to obtain the parsed `*time.Location`
- **Breaking**: `CoordinatorDrainTimeout time.Duration`, `ChannelManagerDrainTimeout time.Duration`, and `SocketModeDrainTimeout time.Duration` replaced by `CoordinatorDrainTimeoutMs int`, `ChannelManagerDrainTimeoutMs int`, and `SocketModeDrainTimeoutMs int`; values are milliseconds, eliminating the YAML quoted-string requirement
- **Breaking**: Constants renamed: `MinDrainTimeout` → `MinDrainTimeoutMs`, `MaxDrainTimeout` → `MaxDrainTimeoutMs`, `DefaultCoordinatorDrainTimeout` → `DefaultCoordinatorDrainTimeoutMs`, `DefaultChannelManagerDrainTimeout` → `DefaultChannelManagerDrainTimeoutMs`, `DefaultSocketModeDrainTimeout` → `DefaultSocketModeDrainTimeoutMs`
- README rewritten with Features section and deployment guidance

## [0.7.1] - 2026-02-26

### Changed
- Runtime `Info` log statements now use static message strings with dynamic values in structured fields; `"event"` field renamed to `"event_type"` in socket mode internal event logs for consistency

## [0.7.0] - 2026-02-26

### Changed
- Requires `github.com/slackmgr/types` v0.4.0; all `types.Metrics` call sites updated to renamed methods (`CounterAdd`, `CounterInc`, `GaugeSet`, `GaugeAdd`)
- `db_cache_requests_total` and rate limit gate counters are now pre-warmed at startup so all label combinations appear at `/metrics` immediately
- `slack_client_requests_total` and `slack_client_cache_hits_total` replaced by `slack_client_cache_requests_total{slack_action, result="hit|miss"}`; hit ratio is now a direct PromQL ratio without subtraction
- `queue_messages_acked_total` and `queue_messages_nacked_total` replaced by `queue_messages_processed_total{queue_type, result}`; result values are `success`, `discarded`, `slack_error`, `db_error`, `move_race`, `lock_timeout`, `gate_timeout`
- `slack_api_rate_limit_duration_seconds` histogram `slack_action` label removed to reduce cardinality

### Fixed
- `active_channel_managers` gauge now correctly reflects the number of active channel managers (was a no-op due to using the wrong metrics method)
- `ResolveTime` and `ArchiveTime` are now calculated from `LastAlertReceived` instead of `alert.Timestamp`, preventing premature archiving for stale-timestamped alerts
- Log timestamps (`last_alert_timestamp`, `resolve_time`, `archive_time`) normalized to UTC, eliminating mixed-timezone output in structured logs

## [0.6.0] - 2026-02-25

### Added
- `config.InfoChannelSettings.TemplateContent` field as an alternative to `TemplatePath`; supports both plain and standard base64-encoded (RFC 4648) Go template strings with transparent auto-detection. Preferred over `TemplatePath` in environments where file mounts are inconvenient (e.g. Kubernetes — embed the template directly in the settings ConfigMap)
- Expanded metrics instrumentation across `manager` and `restapi` packages

### Changed
- Added unit tests for `views.GreetingView`, `views.WebhookInputView`, and `views.InfoChannelView`

## [0.5.1] - 2026-02-24

### Changed
- Bump dependencies to latest versions

## [0.5.0] - 2026-02-24

### Added
- `config.ManagerConfig.IsSingleInstanceDeployment` flag; when true, a nil `ChannelLocker` is accepted and multi-instance safeguards are skipped

### Changed
- **Breaking**: `manager.New()` reduced from 9 positional parameters to 5 required ones (`db`, `alertQueue`, `commandQueue`, `logger`, `cfg`); optional dependencies (`cacheStore`, `locker`, `metrics`, `managerSettings`) are now set via chainable `WithCacheStore`, `WithLocker`, `WithMetrics`, and `WithSettings` methods
- **Breaking**: `restapi.New()` reduced from 6 positional parameters to 3 required ones (`alertQueue`, `logger`, `cfg`); optional dependencies (`cacheStore`, `metrics`, `settings`) are now set via chainable `WithCacheStore`, `WithMetrics`, and `WithSettings` methods
- **Breaking**: `manager.New()` no longer accepts a `RateLimitGate` parameter; the gate is derived automatically from the locker via `WithLocker()` — `RedisChannelLocker` produces a `RedisRateLimitGate`, all other lockers fall back to `LocalRateLimitGate`
- All `With*` methods treat `nil` as a no-op, consistent with the existing `RegisterWebhookHandler` and `WithRawAlertConsumer` patterns
- Default go-cache store is now applied lazily in `Run()` rather than eagerly in `New()`, so callers that chain `WithCacheStore` do not allocate a discarded instance
- Reduce default throttle duration; throttle is now gated on active issue count rather than a fixed timer
- Reduce channel buffer sizes in coordinator and queue consumers

### Fixed
- Rate-limit throttle now counts only active (non-archived) issues, preventing over-throttling when most issues in a channel are already resolved

## [0.4.1] - 2026-02-24

### Changed
- `NewRedisRateLimitGate` now accepts variadic `RedisRateLimitGateOption` instead of positional `keyPrefix` and `maxDrainWait` parameters; use `WithRateLimitGateKeyPrefix` and `WithRateLimitGateMaxDrainWait` to override defaults
- `config.DefaultKeyPrefix` exported as the single source of truth for the `"slack-manager:"` Redis key namespace; `NewDefaultAPIConfig`, `NewDefaultManagerConfig`, and both Redis options constructors now reference it

## [0.4.0] - 2026-02-24

### Added
- `RateLimitGate` interface with `LocalRateLimitGate` (in-process) and `RedisRateLimitGate` (distributed) implementations; when any caller receives a Slack 429, all channel managers pause until the window expires and Socket Mode is quiet
- Global API concurrency semaphore in `SlackAPIClient` (size = `Concurrency` config); all Slack HTTP calls are now gated, not just batch deletions in `Update()`
- `manager.New()` accepts an optional `RateLimitGate` as its last parameter (`nil` uses `LocalRateLimitGate`)

### Changed
- **Breaking**: `SlackClient.Delete()` no longer takes a `*semaphore.Weighted` parameter; concurrency is now enforced globally inside `SlackAPIClient`

### Fixed
- Prevent duplicate issues when concurrent escalation and new-alert processing race to create the same issue in a channel

## [0.3.0] - 2026-02-23

### Added
- `Ratelimit-Limit`, `Ratelimit-Remaining`, and `Ratelimit-Reset` informational headers (IETF draft `ratelimit-headers`) on every `POST /alert` response; multi-channel requests report the most constrained channel
- Code scanning CI workflow uploading gosec and govulncheck results as SARIF to the GitHub Code Scanning dashboard
- `govulncheck` step added to `make test`

### Changed
- Rate limiting now rejects requests **immediately** with HTTP 429 and a `Retry-After` header instead of blocking the goroutine until tokens become available; this removes request latency caused by waiting and makes back-pressure explicit to callers
- **Breaking**: `MaxRequestWaitTime` field removed from `RateLimitConfig`; the corresponding constants (`MinMaxRequestWaitTime`, `MaxMaxRequestWaitTime`) and validation rule are also removed
- `InfDuration` guard added to `checkRateLimit`: when `count > burst`, `ReserveN` returns `rate.InfDuration`; the reservation is cancelled and the delay is capped at 24 h so callers never observe an overflow value
- CI: Security job now enforces gosec via `go install` (replaces Docker action); made the enforcement gate for the `Security` check
- CI: Add path filters to push and pull_request triggers
- README header updated to `slackmgr/core`
- Ignore `*.sarif` files in git

### Fixed
- gosec SSA panic in CI Security job resolved by switching to stable Go toolchain
- Go module cache re-enabled in the Security CI job

## [0.2.3] - 2026-02-20

### Changed
- Make `EncryptionKey` optional in `APIConfig` and `ManagerConfig`: an empty key is now valid and enables graceful degradation. The API rejects alerts with webhook payloads (HTTP 400) and the manager discards them with an error log, instead of blocking startup for deployments that do not use webhooks

### Fixed
- Fix ack/nack error handling in `processAlert` to prevent permanent failures from causing infinite retry loops: validation failures and corrupt DB records (`json.Unmarshal` failure, `nil` `LastAlert`) now ack the message rather than nacking it. Errors from `cleanAlertEscalations` are now propagated and nacked instead of being silently swallowed

## [0.2.2] - 2026-02-20

### Changed
- Enforce non-nil channel locker in `Manager.Run`; passing a nil locker now returns an explicit error instead of panicking later in a distributed environment

## [0.2.1] - 2026-02-19

### Added
- GitHub Actions CI workflow running `gosec`, `go vet`, `go test -race`, and `golangci-lint` on every push and pull request

### Changed
- Bump `go-resty/resty/v2` to v2.17.2
- Bump `redis/go-redis/v9` to v9.18.0
- Bump `bytedance/sonic` to v1.15.0 and `bytedance/sonic/loader` to v0.5.0; add `bytedance/gopkg` v0.1.3
- Bump `gabriel-vasile/mimetype` to v1.4.13
- Bump `go-playground/validator/v10` to v10.30.1
- Bump `goccy/go-yaml` to v1.19.2
- Bump `prometheus/common` to v0.67.5
- Bump `quic-go/qpack` to v0.6.0 and `quic-go/quic-go` to v0.59.0
- Bump `stretchr/objx` to v0.5.3
- Bump `ugorji/go/codec` to v1.3.1
- Bump `golang.org/x/arch` to v0.24.0, `golang.org/x/crypto` to v0.48.0, `golang.org/x/exp` to v0.0.0-20260218203240, `golang.org/x/net` to v0.50.0, `golang.org/x/sys` to v0.41.0, `golang.org/x/text` to v0.34.0
- Increase `golangci-lint` CI timeout from 1m to 5m

## [0.2.0] - 2026-02-19

### Changed
- Rename module to `github.com/slackmgr/core`: update module path from `github.com/peteraglen/slack-manager`, all import paths, and CHANGELOG comparison links
- Update common library dependency to `github.com/slackmgr/types` (renamed from `github.com/peteraglen/slack-manager-common`); replace stale `commonlib` import alias with the unaliased `types` package name throughout

## [0.1.8] - 2026-01-22

### Changed
- Improve logging clarity and reduce noise in queue consumer code

## [0.1.7] - 2026-01-22

### Added
- `RedisFifoQueueProducer`: lightweight write-only producer for use cases that only need to enqueue messages

### Changed
- Refactor `RedisFifoQueue` for cleaner context cancellation handling

### Fixed
- Race conditions and atomicity issues in `RedisFifoQueue`

## [0.1.6] - 2026-01-22

### Changed
- Remove unused `SetDefaults` and unexport `RateLimitConfig.Validate`

## [0.1.5] - 2026-01-22

### Added
- Bounded concurrency and graceful shutdown for Socket Mode event handlers
- `SocketModeClient` interface for improved testability of Socket Mode handling
- Comprehensive unit tests for the `controllers` package (57% coverage) and `models` package (95.6% coverage)
- Comprehensive unit tests for the `restapi` package and `handle_alert.go` rate limiting logic
- Validation for minimum drain timeout values in graceful shutdown configuration
- Comprehensive input validation for `APIConfig`, `ManagerConfig`, `ManagerSettings`, and `SlackClientConfig`
- Documentation comments throughout config packages and public API types

### Changed
- Graceful shutdown with configurable drain phase for in-flight message processing before exit
- `ChannelLock.Release` no longer accepts a `context.Context` parameter (**breaking**)
- `SlackClient` extracted as an interface in the `restapi` package for improved testability
- Flatten `internal/slackapi` subpackage into the `internal` package
- Return JSON error responses from `restapi` instead of plain text
- Simplify rate limiting and improve error handling in `restapi`
- Improve webhook retry policy

### Fixed
- Timeout middleware not applying to registered routes in `Server.Run`
- Panic in `ToJSON` replaced with proper error return
- Typos and wrong format verbs in the Slack package
- Various bugs in models and internal packages

## [0.1.4] - 2026-01-14

### Fixed
- `XReadGroup` blocking forever in Redis FIFO queue

## [0.1.3] - 2026-01-14

### Fixed
- Deadlock in Redis FIFO queue at shutdown

## [0.1.2] - 2026-01-14

### Added
- Redis Streams FIFO queue implementation
- Improved test coverage for Redis FIFO queue

### Changed
- Replace panics with proper error handling in manager package

## [0.1.1] - 2026-01-02

### Added
- CLAUDE.md project guidance file

### Fixed
- Bug fixes and additional test coverage for config package

## [0.1.0] - 2026-01-02

### Added
- Support multiple raw alert consumers via `WithRawAlertConsumer`

### Changed
- Replace Gorilla mux/handlers with Gin framework for HTTP routing
- Rename `api` package to `restapi`
- Improve panic recovery in REST API

## [0.0.62] - (Previous Release)

See git history for changes in v0.0.62 and earlier versions.

[Unreleased]: https://github.com/slackmgr/core/compare/v0.51.0...HEAD
[0.51.0]: https://github.com/slackmgr/core/compare/v0.50.0...v0.51.0
[0.50.0]: https://github.com/slackmgr/core/compare/v0.49.0...v0.50.0
[0.49.0]: https://github.com/slackmgr/core/compare/v0.48.2...v0.49.0
[0.48.2]: https://github.com/slackmgr/core/compare/v0.48.1...v0.48.2
[0.48.1]: https://github.com/slackmgr/core/compare/v0.48.0...v0.48.1
[0.48.0]: https://github.com/slackmgr/core/compare/v0.47.0...v0.48.0
[0.47.0]: https://github.com/slackmgr/core/compare/v0.46.0...v0.47.0
[0.46.0]: https://github.com/slackmgr/core/compare/v0.45.0...v0.46.0
[0.45.0]: https://github.com/slackmgr/core/compare/v0.44.0...v0.45.0
[0.44.0]: https://github.com/slackmgr/core/compare/v0.43.0...v0.44.0
[0.43.0]: https://github.com/slackmgr/core/compare/v0.42.1...v0.43.0
[0.42.1]: https://github.com/slackmgr/core/compare/v0.42.0...v0.42.1
[0.42.0]: https://github.com/slackmgr/core/compare/v0.41.0...v0.42.0
[0.41.0]: https://github.com/slackmgr/core/compare/v0.40.1...v0.41.0
[0.40.1]: https://github.com/slackmgr/core/compare/v0.40.0...v0.40.1
[0.40.0]: https://github.com/slackmgr/core/compare/v0.39.1...v0.40.0
[0.39.1]: https://github.com/slackmgr/core/compare/v0.39.0...v0.39.1
[0.39.0]: https://github.com/slackmgr/core/compare/v0.38.1...v0.39.0
[0.38.1]: https://github.com/slackmgr/core/compare/v0.38.0...v0.38.1
[0.38.0]: https://github.com/slackmgr/core/compare/v0.37.0...v0.38.0
[0.37.0]: https://github.com/slackmgr/core/compare/v0.36.1...v0.37.0
[0.36.1]: https://github.com/slackmgr/core/compare/v0.36.0...v0.36.1
[0.36.0]: https://github.com/slackmgr/core/compare/v0.35.0...v0.36.0
[0.35.0]: https://github.com/slackmgr/core/compare/v0.34.0...v0.35.0
[0.34.0]: https://github.com/slackmgr/core/compare/v0.33.1...v0.34.0
[0.33.1]: https://github.com/slackmgr/core/compare/v0.33.0...v0.33.1
[0.33.0]: https://github.com/slackmgr/core/compare/v0.32.0...v0.33.0
[0.32.0]: https://github.com/slackmgr/core/compare/v0.31.0...v0.32.0
[0.31.0]: https://github.com/slackmgr/core/compare/v0.30.0...v0.31.0
[0.30.0]: https://github.com/slackmgr/core/compare/v0.29.1...v0.30.0
[0.29.1]: https://github.com/slackmgr/core/compare/v0.29.0...v0.29.1
[0.29.0]: https://github.com/slackmgr/core/compare/v0.28.0...v0.29.0
[0.28.0]: https://github.com/slackmgr/core/compare/v0.27.0...v0.28.0
[0.27.0]: https://github.com/slackmgr/core/compare/v0.26.2...v0.27.0
[0.26.2]: https://github.com/slackmgr/core/compare/v0.26.1...v0.26.2
[0.26.1]: https://github.com/slackmgr/core/compare/v0.26.0...v0.26.1
[0.26.0]: https://github.com/slackmgr/core/compare/v0.25.0...v0.26.0
[0.25.0]: https://github.com/slackmgr/core/compare/v0.24.0...v0.25.0
[0.24.0]: https://github.com/slackmgr/core/compare/v0.23.1...v0.24.0
[0.23.1]: https://github.com/slackmgr/core/compare/v0.23.0...v0.23.1
[0.23.0]: https://github.com/slackmgr/core/compare/v0.22.0...v0.23.0
[0.22.0]: https://github.com/slackmgr/core/compare/v0.21.2...v0.22.0
[0.21.2]: https://github.com/slackmgr/core/compare/v0.21.1...v0.21.2
[0.21.1]: https://github.com/slackmgr/core/compare/v0.21.0...v0.21.1
[0.21.0]: https://github.com/slackmgr/core/compare/v0.20.0...v0.21.0
[0.20.0]: https://github.com/slackmgr/core/compare/v0.19.0...v0.20.0
[0.19.0]: https://github.com/slackmgr/core/compare/v0.18.0...v0.19.0
[0.18.0]: https://github.com/slackmgr/core/compare/v0.17.0...v0.18.0
[0.17.0]: https://github.com/slackmgr/core/compare/v0.16.0...v0.17.0
[0.16.0]: https://github.com/slackmgr/core/compare/v0.15.0...v0.16.0
[0.15.0]: https://github.com/slackmgr/core/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/slackmgr/core/compare/v0.13.0...v0.14.0
[0.13.0]: https://github.com/slackmgr/core/compare/v0.12.7...v0.13.0
[0.12.7]: https://github.com/slackmgr/core/compare/v0.12.6...v0.12.7
[0.12.6]: https://github.com/slackmgr/core/compare/v0.12.5...v0.12.6
[0.12.5]: https://github.com/slackmgr/core/compare/v0.12.4...v0.12.5
[0.12.4]: https://github.com/slackmgr/core/compare/v0.12.3...v0.12.4
[0.12.3]: https://github.com/slackmgr/core/compare/v0.12.2...v0.12.3
[0.12.2]: https://github.com/slackmgr/core/compare/v0.12.1...v0.12.2
[0.12.1]: https://github.com/slackmgr/core/compare/v0.12.0...v0.12.1
[0.12.0]: https://github.com/slackmgr/core/compare/v0.11.1...v0.12.0
[0.11.1]: https://github.com/slackmgr/core/compare/v0.11.0...v0.11.1
[0.11.0]: https://github.com/slackmgr/core/compare/v0.10.1...v0.11.0
[0.10.1]: https://github.com/slackmgr/core/compare/v0.10.0...v0.10.1
[0.10.0]: https://github.com/slackmgr/core/compare/v0.9.3...v0.10.0
[0.9.3]: https://github.com/slackmgr/core/compare/v0.9.2...v0.9.3
[0.9.2]: https://github.com/slackmgr/core/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/slackmgr/core/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/slackmgr/core/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/slackmgr/core/compare/v0.7.1...v0.8.0
[0.7.1]: https://github.com/slackmgr/core/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/slackmgr/core/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/slackmgr/core/compare/v0.5.1...v0.6.0
[0.5.1]: https://github.com/slackmgr/core/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/slackmgr/core/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/slackmgr/core/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/slackmgr/core/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/slackmgr/core/compare/v0.2.3...v0.3.0
[0.2.3]: https://github.com/slackmgr/core/compare/v0.2.2...v0.2.3
[0.2.2]: https://github.com/slackmgr/core/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/slackmgr/core/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/slackmgr/core/compare/v0.1.8...v0.2.0
[0.1.8]: https://github.com/slackmgr/core/compare/v0.1.7...v0.1.8
[0.1.7]: https://github.com/slackmgr/core/compare/v0.1.6...v0.1.7
[0.1.6]: https://github.com/slackmgr/core/compare/v0.1.5...v0.1.6
[0.1.5]: https://github.com/slackmgr/core/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/slackmgr/core/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/slackmgr/core/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/slackmgr/core/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/slackmgr/core/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/slackmgr/core/compare/v0.0.62...v0.1.0
[0.0.62]: https://github.com/slackmgr/core/releases/tag/v0.0.62
