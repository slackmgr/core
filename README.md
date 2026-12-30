# slackmgr/core

[![Go Reference](https://pkg.go.dev/badge/github.com/slackmgr/core.svg)](https://pkg.go.dev/github.com/slackmgr/core)
[![Go Report Card](https://goreportcard.com/badge/github.com/slackmgr/core)](https://goreportcard.com/report/github.com/slackmgr/core)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![CI](https://github.com/slackmgr/core/workflows/CI/badge.svg)](https://github.com/slackmgr/core/actions)

Slack Manager turns a Slack channel into a structured, low-noise incident surface. Instead of a flood of individual alert messages, it maintains one continuously-updated post per problem — tracking state, grouping correlated alerts, escalating when needed, and archiving automatically when an issue is resolved. Teams react with emojis to take action, and external systems connect via webhooks, all without leaving Slack.

This repository contains the core library: two importable Go packages (`restapi` and `manager`) that are embedded in a host application alongside a database, and your choice of message queue, logging, and metrics. A [PostgreSQL database](#database) is included.

## When to Use This Library

Import this library only if you are **building a Slack Manager host application** — a program that runs the alert ingestion server and/or the Slack manager service.

Use [go-client](https://github.com/slackmgr/go-client) to send alerts to a running Slack Manager.

## Features

### Alerts and Issues

Plain Slack integrations produce a flood of individual messages during an incident — one per alert, no grouping, no history, no lifecycle. Slack Manager replaces that with a single, continuously-updated Slack post per problem. When an alert arrives, Slack Manager checks whether an issue with the same **correlation ID** already exists in the target channel. If one does, the existing post is updated in place with the latest information rather than a new message being created. No matter how many alerts fire for the same problem — whether it's ten or ten thousand — the channel shows exactly one post per issue, keeping things readable during incident storms and making it immediately clear what is still ongoing versus what has been resolved.

Correlation IDs can be set **explicitly** by the alert producer (for example, the name of a failing service or a specific incident identifier) or omitted to let Slack Manager generate one automatically from the alert's content. Explicit IDs are powerful: they allow alerts from entirely different tools, systems, and alert types to converge into a single issue, giving a unified view of a problem regardless of how many monitoring systems detected it.

### Severity Levels

Every alert carries a severity: **panic**, **error**, **warning**, **info**, or **resolved**. Severity is the primary signal Slack Manager uses to make decisions — it determines the status icon displayed on the Slack post, controls how issues are ordered within a channel, governs whether escalation rules can trigger, and influences archival behaviour. A resolved-severity alert closes an issue rather than updating it. An info-severity alert is treated as a one-off notification with no ongoing lifecycle, since there is nothing to follow up on.

### Severity-Based Reordering

In a busy Slack channel, the most critical issues should always be the most visible. Slack Manager automatically repositions issues by severity so that the highest-priority problems sit at the bottom of the channel — where fresh messages naturally appear and eyes naturally land. When an issue's severity changes, whether due to a new incoming alert or an escalation rule triggering, it is moved to the correct position automatically. During a large-scale incident with many simultaneously open issues, reordering is suspended once the number of open issues exceeds a configurable threshold, preventing the API call volume from compounding an already difficult situation.

### Emoji-Driven Issue Management

Users interact with issues by reacting with emojis directly on the Slack post — no external commands, no dashboards to open, no bots to address. The reaction is both the discovery mechanism and the action trigger: the person who spots the issue can act on it immediately, right where they see it. Available actions:

| Reaction | Action |
|----------|--------|
| `:white_check_mark:` | Mark the issue as resolved — the post updates to a resolved state and begins its archiving countdown |
| `:eyes:` | Mark yourself as investigating — your display name appears on the post so the team knows someone is looking at it |
| `:mask:` | Mute the issue — shows a muted status emoji and who muted it, and sorts the issue with resolved issues, without closing or hiding it. Muting does not stop [escalation](#issue-escalation) |
| `:firecracker:` | Terminate — archive the issue immediately, regardless of its state |
| `:information_source:` | Toggle the visibility of interactive action buttons on the post |

The option buttons (move issue, issue details) can be always visible instead, for all channels with `alwaysShowOptionButtons: true` in the manager settings, or for single channels with `alwaysShowOptionButtons: true` in their `alertChannels` entry:

```yaml
alertChannels:
  - id: C1234567890
    alwaysShowOptionButtons: true
```

Removing a reaction reverses the action: unreacting `:white_check_mark:` reopens the issue, unreacting `:eyes:` removes your name, and so on. Resolve, mute, and terminate require admin rights (unless the channel opens them to all members, see [Admin Controls](#admin-controls)); marking yourself as investigating is open to anyone in the channel. All emoji triggers are configurable, so teams can remap actions to whichever emojis fit their workflow. Reactions on posts not created by the app itself (for example, posts from another Slack app) are ignored.

### Alert Routing via Route Keys

Alert producers do not need to know Slack channel IDs — identifiers that are opaque, environment-specific, and painful to manage in configuration files. Instead, an alert can specify a **route key**: a human-readable, semantic identifier such as `"payments"`, `"infra/database"`, or `"europe-west-1"`. Slack Manager maps route keys to channels using a routing table configured on the server side, so channel assignments can be changed at any time without touching the alerting systems.

Routing rules support four match strategies, evaluated in priority order: exact match, prefix match, regex match, and a catch-all fallback. Rules can also be scoped to specific alert types, so the same route key can direct a `"security"` alert to a different channel than a `"metrics"` alert. An alert whose type no typed rule matches normally falls back to the rules without a type; list the type in `strictAlertTypes` to prevent that, so a separate line of alerts with its own channels never leaks into the regular channels and unmatched alerts of that type go to the catch-all rule with the same type (which is then required). The routing table is hot-reloaded every ten seconds without a restart. Each rule can have an optional `owner` (free text, typically a team), so other applications can look up who owns a route key with `GET /mappings/match`.

#### Routes

Routes are an alternative, more compact format for the routing table, with one entry per team:

```yaml
keySeparators: ["-", "/"]
strictAlertTypes: [compliance]

fallback:
  channels:
    default: C3456789012
    compliance: C4567890123

routes:
  - name: payments             # required, unique
    description: Payments team # optional
    owner: team-payments       # optional
    domain: Commerce           # optional
    keys: [payments, "checkout*"]
    channels:
      default: C1234567890
      compliance: C2345678901
```

- A key matches the identical route key, and route keys that start with the key followed by one of the `keySeparators`: `payments` matches `payments`, `payments-api` and `payments/api`, but not `paymentsapi`. Without `keySeparators`, only the identical route key matches
- `*` at the start or end of a key is a wildcard: `checkout*`, `*-checkout`, `*-checkout-*`
- The longest matching key of all routes decides which route is used, so the order of the routes does not matter. `payments` is preferred over `payments*`. Keys with a leading `*` are only used when no other key matches, in the order they are listed. The same key cannot be used twice
- The alert type then decides the channel: the route's channel for the type, the route's `default`, the fallback's channel for the type, or the fallback's `default`. The `default` channels are not used for `strictAlertTypes`, so each of them must have a fallback channel. If a route has no channel for an alert, less specific routes are not tried
- `owner` and `domain` are free text, and do not affect routing. `GET /routes` and `GET /routes/match` return them. Routing rules have no `domain`, so the `/mappings` endpoints do not return it
- `routes`, `keySeparators` and `fallback` cannot be combined with `routingRules`. A file with both is rejected
- The API endpoints for routing rules also work with routes, see `GET /mappings` in [API Server](#api-server-restapi)

Versions before v0.48.0 ignore the routes format. When downgrading, change the settings back to `routingRules` first.

#### Checking a Settings File

Load the settings file with `config.ParseAPISettings`. It rejects what a general configuration library ignores or converts, such as misspelled fields, unquoted numbers and a second YAML document, and then validates the settings.

The `check-routing` command uses the same function, so it accepts and rejects the same files as an application that does. Run it before a change is deployed, with the version of `core` that the application uses:

```bash
go run github.com/slackmgr/core/cmd/check-routing@<version> -strict -old current.yaml new.yaml
```

- It also gives warnings for settings that are valid, but probably wrong: a misspelled strict alert type, routes without an owner or a default channel, a channel shared by different owners, keys that never match, no `keySeparators`, and more (`APISettings.Warnings`). With `-strict`, warnings make it fail
- With `-old`, it lists the route keys that change channel or owner. It tests variants of every pattern in both files, and the route keys in an optional file (`-keys`). Differences do not make it fail
- It cannot tell if a Slack channel exists, or if it is the right one

### Alert Routing to Single Users

An alert can also be sent to a single Slack user, as a direct message from the app, with a **recipient key** (`recipientKey`). The key is opaque to Slack Manager: a pluggable recipient resolver in the host application (`Server.WithRecipientResolver`, implementing `types.RecipientResolver`) decides which user a key means, and whether the caller may send to that user. A typical resolver maps a service, owner or email in the key to a person, e.g. by looking it up in a service catalog.

```go
server := restapi.New(alertQueue, logger, apiCfg).
    WithRecipientResolver(types.RecipientResolverFunc(func(ctx context.Context, alert *types.Alert, principal *types.Principal) (*types.Recipient, error) {
        email, ok := owners.Lookup(alert.RecipientKey) // your own lookup
        if !ok {
            return nil, nil // no recipient: fall back to the route key
        }
        return &types.Recipient{Email: email}, nil
    }))
```

Routing order:

1. `slackChannelId` (body or path) always wins, and the resolver is not called
2. `recipientKey`: the resolver returns a user ID or an email. Emails are looked up with `users.lookupByEmail` (cached for an hour), and the direct message is opened with `conversations.open` (cached for 24 hours)
3. `routeKey`: used when the recipient key resolves to no one. Without a route key, the alert is rejected with HTTP 400 (`recipient_not_found`), and the fallback routing rule is not used
4. The fallback routing rule, for alerts with neither a recipient key nor a route key

The resolver gets the authenticated principal (nil if there is none, and for alerts from raw alert queues), and authorizes the request: an error wrapping `types.ErrForbidden` rejects the request with HTTP 403 (`forbidden_recipient`), also when authentication is disabled. The channel access rules do not apply to direct messages. Any other error, an invalid recipient, or a timeout (`APIConfig.RecipientResolverTimeoutMs`, default 5000) rejects the request with HTTP 500 (`recipient_resolver_failed`), so that the client retries; it never falls back to the route key. Alerts from raw alert queues are retried too. A user without a Slack account for the email gets HTTP 400 (`recipient_not_found`), and a user that a direct message cannot be opened with (deactivated, not visible, or a bot) HTTP 400 (`recipient_unavailable`). Without a resolver, every recipient key resolves to no one.

Issues in direct messages work like issues in channels, with these differences:

- **Stable recipients:** the resolver must return the same recipient for the same alert for as long as its issue is open. An issue stays in the direct message it was created in: if the answer changes, later alerts create a new issue in the new recipient's direct message, and the old issue is left behind (until it is resolved or archived). For targets that rotate, such as on-call schedules, route to a shared channel instead, and use mentions
- **Admin rights:** the recipient is an admin of their own direct message, so they can resolve, mute and terminate issues there, and use webhooks for channel admins
- **No moves, except handoff:** issues cannot be moved into a direct message, and only a handoff (see below) moves them out of one. Alerts routed to a direct message with an escalation `moveToChannel` are rejected with HTTP 400, and the manager ignores such moves
- **Metrics:** all direct messages share the `channel` label value `direct_message`
- **Recipients that leave:** the direct message with a deactivated user is reported as archived, and alerts to it are rejected with HTTP 400
- **Stored recipient:** the manager stores the Slack user ID and name (real name, else display name) of the recipient on the issue, looked up with `conversations.info` and `users.info` at most once per channel info cache TTL. Issues created before v0.43.0 get them in the next processing cycle. The API also stores the route channel: the channel that the route key and alert type map to (match-all rules skipped), even if the handoff is disabled or not allowed. Both are kept after a handoff, and exposed by insights (see [Insights](#insights)). Email addresses are never stored

#### Handing off direct message issues

The team that sends an alert to a person often wants to follow up. An alert routed to a recipient that also has a `routeKey`, and has `issueFollowUpEnabled` set, gets a button in the direct message ("Move to team channel" by default) that lets the recipient **hand off** the issue to the channel that the route key and alert type map to: the same channel the alert would reach without a recipient key. After a confirmation, the issue is moved to that channel, like a regular move:

- **One-way:** a handed off issue cannot be moved back to the direct message, or on to another channel (by a Slack user or an escalation)
- **Later alerts** with the same correlation ID follow the issue to the channel. When the issue is archived, the handoff ends: a new issue with the same correlation ID starts in the direct message again
- **Notice:** the Slack post is removed from the direct message, and a short notice tells who handed off the issue, and where to
- **Admin rights:** in the channel, the channel's admin rules apply, so the recipient may no longer be an admin of the issue
- **Target channel:** the API looks up the channel for each alert, with the routing rules (match-all rules are skipped, so no rule match means no button), and passes it to the manager with the alert. If channel authorization is enabled, and the caller may not send alerts to the channel, the alert is still accepted, but without the button. The manager checks when the button is clicked that the app is a member of the channel
- **Open issue in the channel:** if the channel already has an open issue with the same correlation ID, the handoff is refused, since the channel would get two open issues for the same alert. The recipient can try again when that issue is resolved. The same applies to moves by Slack users and escalations (an escalation still applies its severity and mentions)
- **Configuration:** the button text is set by `ManagerSettings.HandoffButtonText`, and per alert by `handoff.buttonText` (at most 25 characters). `handoff.disabled` turns the handoff off for the alert. The button is not shown once the issue is resolved or archived
- **Follow-up required:** alerts without `issueFollowUpEnabled` are fire-and-forget: their issues are archived 30 seconds after the alert is received, so they get no button

Handoffs are processed as `move_issue` commands, and recorded as `issue.moved` insights events with the reason `handoff`.

The calls of the resolver are counted in `recipient_resolutions_total{result}` (`found`, `not_found`, `forbidden`, `error`, `timeout`), and timed in `recipient_resolution_duration_seconds`. The Prometheus webhook reads the recipient key from the `recipientKey` or `recipient_key` annotation or label.

### Automatic Issue Resolution

In most monitoring setups, someone has to manually close alerts once a problem is fixed. Slack Manager eliminates that toil: issues with follow-up enabled resolve themselves automatically after a configurable quiet period during which no new alerts arrive for that correlation ID. This keeps channels clean without requiring human intervention for issues that heal on their own.

When an issue auto-resolves, the outcome can be configured in two ways. Marking it as **resolved** signals that the problem went away cleanly. Marking it as **inconclusive** signals that it disappeared without anyone confirming whether it was genuinely fixed or simply stopped firing — useful for distinguishing real resolutions from silent failures. After resolution, the issue remains visible in the channel for a configurable archiving delay, giving the team a chance to review it. During that window, a new alert with the same correlation ID will reopen the issue rather than creating a duplicate.

### The `:status:` Keyword

Alert text often needs to reflect the current state of the issue, but alert producers have no way to know what state an issue will be in when the post is read. The `:status:` keyword bridges that gap. When `:status:` appears anywhere in an alert's header or body text, Slack Manager replaces it with a live emoji that reflects the issue's actual current state: `:scream:` for panic, `:x:` for error, `:warning:` for warning, `:white_check_mark:` when resolved, and so on. As the issue changes state — whether through a new alert, an emoji action, or escalation — the icon in the post updates automatically, providing an at-a-glance status without the alert producer having to manage it. 

### Issue Escalation

Not every alert gets the same sense of urgency over time. A warning that has been sitting unacknowledged for two hours probably deserves more attention than it got initially. Slack Manager's escalation rules let you codify that intuition: each alert can define up to three escalation points that trigger after configurable delays if the issue is still open.

Each escalation rule can independently take one or more actions: **raise the severity** (promoting the issue to a higher urgency level and repositioning it in the channel), **add Slack mentions** (notifying on-call engineers or teams directly within the post), or **move the issue to a different channel** (routing it to a dedicated incident channel when it crosses a threshold). Multiple rules on the same alert create a stepped escalation ladder — a warning might notify a team lead after 30 minutes and page the whole team after two hours, without any external tooling.

Escalation does not fire for resolved, info, fire-and-forget or archived issues. Muting an issue with `:mask:` does not stop escalation: a muted issue still gets the new severity, the mentions and the move. Escalation mentions follow the same [muting](#slack-mentions) as other mentions: each notifies at most once an hour per issue, except when the escalation raises the severity, which re-creates the post so that its mentions notify.

### Slack Mentions

Mentions notify people only in the alert `text` and in escalation `slackMentions`. In all other fields (header, author, host, footer, fields, fallback text, `textWhenResolved`, webhook status text) they are shown, but notify no one.

Supported forms in `text`:

| Target | Syntax |
|---|---|
| User | `<@U0123456789>`, or the user's handle: `@jane` |
| User, by email address | `<@jane@example.com>` (optionally with a label: `<@jane@example.com\|Jane>`) |
| User group | `<!subteam^S0123456789>`, or the group's handle: `@oncall` |
| Channel members | `<!here>`, `<!channel>`, `@here`, `@channel` |

- Plain handles are resolved by Slack (user handles) or translated by the API (user group handles, see below). Handles in code blocks and inline code are ignored, as in Slack.
- Explicit mentions may have a label (`<@U0123456789|jane>`), which is shown when the mention is muted. Slack does not accept labels with spaces in user mentions: `<@U0123456789|Jane Doe>` is shown as text, and notifies no one.
- `@everyone` never notifies, in any form: it is shown as bold `@everyone`.
- Mentions are neutralised by replacing explicit mentions with bold text (their label, or else the name of the user or user group), and by inserting an invisible word joiner after the `@` of plain handles, which stops Slack from resolving them.

Escalation `slackMentions` accept `<!here>`, `<!channel>`, `<@U…>`, `<!subteam^S…>` (no labels), `<@jane@example.com>` and `@handle`, at most 10 per escalation. The `types` package has helpers to build them (`types.UserMention`, `types.EmailMention`, `types.UserGroupMention`, `types.HandleMention`, `types.MentionHere`, `types.MentionChannel`).

**Muting:** each mention notifies at most once an hour per issue. When an alert updates the issue within an hour of a mention notifying, that mention is muted, while new mentions in the same text still notify. Slack only notifies when a post is created, not when it is updated: an escalation to a higher severity re-creates the post, and its mentions always notify. Muted user and user group mentions are shown with the user's display name or the group's handle (`users.info` and `usergroups.list`, cached, at most 2 seconds per post; otherwise the ID).

**Translation in the API:** email mentions and user group handles are translated by the API server, before the alert is queued, so email addresses are never stored:

- Email mentions become user mentions (`users.lookupByEmail`). At most 10 distinct addresses are looked up per alert text. An unresolved address (no active Slack user, a Slack error, or the time limit) is posted as plain text (its label, or else the address) in the text, and dropped from escalations.
- Plain handles in the text, and `@handle` escalation mentions, that match the handle of a user group become user group mentions (`usergroups.list`). Other handles are kept as they are.
- All lookups in a request run in parallel, once per distinct address, never wait for Slack rate limits, and take at most `APIConfig.MentionLookupTimeoutMs` (`mentionLookupTimeoutMs`, default 5000, range 100–10000) in total. A failed lookup never fails the alert.
- The results are counted in `email_mention_lookups_total{result}` and `group_mention_lookups_total{result}`.

### Interactive Webhooks (Actionable Buttons)

Slack Manager can embed up to five interactive buttons directly on an issue's Slack post. When clicked, a button triggers an outbound callback to a configurable target — by default an HTTP POST to any URL, but the delivery mechanism is fully extensible. The action happens without the user leaving Slack, and without them needing to know the URL or payload format.

Before sending, a button can optionally display a confirmation dialog, collect free-text input, or present checkboxes — allowing the webhook recipient to receive context from the user alongside the fixed payload (such as a reason for the action, or a selection from pre-defined options). Access to each button is independently controlled: buttons can be restricted to channel admins, global admins, or open to all channel members, and can be configured to appear only when the issue is open, only when it is resolved, or always.

Webhook dispatch is governed by the `manager.WebhookHandler` interface. Each handler declares which targets it claims via `ShouldHandleWebhook` and delivers the payload via `HandleWebhook`. Registered handlers are evaluated in order; the first match wins. Additional handlers can be registered with `mgr.RegisterWebhookHandler`. The built-in HTTP handler is always evaluated last, as a fallback for any `http://` or `https://` URL not claimed by a registered handler. Its per-request timeout is set with `ManagerConfig.WebhookTimeoutSeconds` (default 5, range 1–15). Failed requests (connection errors, HTTP 429 and 5xx) are retried twice, each attempt with the full timeout. To use different settings for some targets, register your own `manager.NewHTTPWebhookHandler(...).WithRequestTimeout(...)`, which takes precedence. The `sqs` and `pubsub` plugins (see [Plugins](#plugins) below) each provide a handler that intercepts targets whose format matches their respective service — an SQS queue URL or a Pub/Sub topic name — and publishes the callback payload directly to that queue or topic instead of making an HTTP call. Any custom delivery target is supported by implementing the two-method interface.

The user who clicked the button gets feedback on whether the webhook was delivered:

- **With a confirmation dialog:** the dialog stays open after submission and shows the status — first *sending*, then *sent*, *rejected* or *failed* with a reason. If the user closes the dialog before the outcome is known, failures, rejections and messages from the receiving system are reported in an ephemeral message instead (plain successes are not).
- **Without a confirmation dialog:** failures, rejections and messages from the receiving system are reported in an ephemeral message. Plain successes are silent, keeping these buttons lightweight.

Failure reasons are user-friendly categories (e.g. timed out, receiving system unreachable, rejected with HTTP 422) and never include the target URL. The status reflects delivery only: any change to the alert itself is up to the receiving system, which typically updates the alert via the API. Custom handlers can return (wrap) a `manager.WebhookHTTPError` to include an HTTP status code in the failure reason.

**Feedback from the receiving system:** a synchronous receiver can respond with a result body (`types.WebhookResponse`) to give the clicking user a message, e.g. a validation error or "3 pods will be restarted, the alert is updated in about 2 minutes":

```json
{"slackManagerResult": {"message": "3 pods will be restarted", "afterClick": {"hideButtons": "all", "statusText": "Restart in progress"}}}
```

- The body is only read if the content type is `application/json`, it is at most 16 KiB, and it has the top-level `slackManagerResult` key. Other bodies (including other JSON) are ignored, so existing receivers are unaffected. Invalid results are ignored and logged at info level.
- The HTTP status code decides the outcome: **2xx** means the request was accepted (the message is shown with *sent*); **4xx** with a result body means it was rejected (the message is shown with *rejected*, instead of the generic failure reason). 4xx without a result body, 429 and 5xx are failures as before. When requests are retried (429, 5xx), only the final response counts.
- Messages are shown as plain text (no mentions or links), max 1000 characters.
- On 2xx, the optional `afterClick` (same fields as `types.Webhook.AfterClick`, see below) sets the post-click state for this click, overriding the webhook's own `AfterClick` (if any). It is ignored on 4xx. `hideWebhookIds` that don't match a webhook on the alert are ignored.
- The receiver must respond within the HTTP handler timeout (`ManagerConfig.WebhookTimeoutSeconds`, default 5 seconds, max 15), which limits how much validation it can do synchronously.
- Only synchronous handlers can give feedback. Custom handlers opt in by implementing `manager.WebhookResultHandler` (`HandleWebhookWithResult`, returning a `*types.WebhookResult`), and reject a request by returning (wrapping) a `manager.WebhookRejectedError`. The built-in HTTP handler implements it; the `sqs` and `pubsub` handlers have no response, so those receivers use the alert API instead.

Receiving systems often take a while before they update the alert. A webhook can define an optional post-click state (`types.Webhook.AfterClick`), so everyone in the channel sees that the action is in progress, and duplicate clicks are avoided:

- When the webhook is **delivered**, the post hides the clicked button, all webhook buttons, or the listed webhooks (`HideButtons`, `HideWebhookIDs`), and shows a status line below the buttons: the optional `StatusText`, the button, the user who clicked it and the time. Slack mentions in `StatusText` notify no one.
- **Any alert** for the issue clears the state and restores the normal post, even if the alert is otherwise unchanged or ignored (e.g. not newer, or the issue is already resolved).
- An alert that clears a pending or shown state updates the post immediately, bypassing the [post update throttling](#post-update-throttling). Receiving systems often re-send the alert right after the click, so the user sees the result without delay.
- If no alert arrives within `ResetAfterSeconds` (default 5 minutes, max 24 hours), the buttons are shown again with a note that no update was received.
- If delivery **fails**, the post is unchanged; the clicking user is informed as described above.
- If the button is clicked again (e.g. another visible button with after-click settings), the latest click wins.
- The receiving system can return its own `afterClick` (see above), also for webhooks without `AfterClick`. For such webhooks, the state is only applied if no alert was received since the click (or within 5 seconds before it, to allow for clock differences between manager instances) and no newer click is pending or shown.

To apply the state under the channel lock, the manager sends an internal `webhook_result` command to the command queue when the result is known. This only happens for webhooks with `AfterClick`, or when the receiving system returned `afterClick`, so such clicks produce two command queue messages. Webhook result commands are not recorded as insights command events.

**Archived issues:** webhook buttons no longer work once an issue is archived, so they are removed from its Slack post. This matters for buttons that are still shown when the issue is archived: `displayMode: always` or `resolved_issue`, and buttons on fire-and-forget alerts. The handoff button (see [Handing off direct message issues](#handing-off-direct-message-issues)) is removed the same way, if the post may still show it. The archiving never waits for the post update: after the archived issues are saved, the manager sends an internal `remove_archived_buttons` command per post to the command queue (at most 10 per channel per processing run). The command updates the post under the channel lock, never waits for Slack rate limits, and never saves the issue. After a rate limit, transient error or timeout, the command is sent to the queue again (at most 3 attempts), so that commands already queued for the channel run first, and the rate limit gate pauses the channel until the rate limit window has passed. If the buttons can't be removed, a click on one tells the user that the issue has been archived. Remove archived buttons commands are not recorded as insights command events.

Webhook payloads are AES-256 encrypted in transit between the API server and the Manager, so both components must share a common `EncryptionKey`. When no key is configured, the API rejects alerts that include webhooks with HTTP 400, preventing unencrypted payloads from reaching the queue.

### Notification Delay

Not every problem that fires an alert warrants a Slack notification. Transient infrastructure blips, brief overload spikes, and self-healing failures often resolve within seconds — but without a delay mechanism they would still generate posts that clutter the channel and erode trust in the alerting system.

Alerts can specify a notification delay: the Slack post will not be created until the delay elapses. If the issue resolves itself within that window — because a subsequent `resolved`-severity alert arrives — no Slack post is ever created. Only problems that remain open past the threshold surface in Slack, dramatically reducing noise for teams that operate in environments with frequent transient events. The delay is calculated from the time the issue is first created, so it remains consistent regardless of how many alerts arrive in the interim.

### Alert Deduplication and Noise Filtering

Beyond grouping alerts by correlation ID, individual alerts can carry a list of text patterns to filter out. If an incoming alert's text matches any of those patterns, the alert is silently discarded without updating or reopening the issue. This is useful for suppressing known-noisy variants of an alert — log noise at the tail end of a deployment, repeated low-signal warnings from a chatty dependency — while still allowing the main alert to flow through normally.

### Post Update Throttling

Slack allows about 50 post updates per minute per workspace, shared by all channels. Monitoring systems that send the same alert repeatedly (e.g. every few seconds) would otherwise update the issue post on every alert, and a single noisy issue could exhaust the budget. When Slack rate limits a post, update or delete, all channels pause until the rate limit window has passed, which delays new alerts as well (see [Slack Rate Limits and Caching](#slack-rate-limits-and-caching)).

Updates of an existing post are therefore classified by what changed since the post was last updated:

| Change | Examples | Throttling |
|---|---|---|
| Significant | Status (alert or resolved), severity, header, buttons, webhook post-click state, user actions (resolved, investigated, muted), active mentions, sender name and icon | Never throttled |
| Content | Text, fields, author, host, link, footer, fallback text | Shown immediately if the content has not changed recently. Otherwise at most once per window: the window starts at `minThrottleDurationSeconds` (default 10), doubles while the content keeps changing, and is capped at `maxThrottleDurationSeconds` (default 60). It is reset once the content has been stable for twice the max duration |
| Footer only | Last alert time and alert count | At most once per `maxThrottleDurationSeconds` (default 60) |

New posts are never throttled. A throttled update is not lost: the issue keeps its update flag, and the post is updated by the next alert or channel processing run (every `issueProcessingIntervalSeconds`, default 10) after the window has passed. With the defaults, a stream of alerts with changing text updates the post after about 0, 10, 30 and 70 seconds, and then about once per minute.

`minIssueCountForThrottle` is deprecated and ignored, since throttling no longer depends on the number of open issues in the channel.

### Slack Rate Limits and Caching

Slack rate limits each API method separately. A 429 (rate limited) response is handled according to the method's group:

| Group | Methods | On a 429 |
|---|---|---|
| Write | `chat.postMessage`, `chat.update`, `chat.delete` | The global rate limit gate is signalled. All channel managers pause before their next alert, command or issue processing run, until the `Retry-After` window (+2 seconds) has passed. The wait happens between runs, never while a channel lock is held |
| Other | All other methods: lookups such as `conversations.info`, `conversations.members`, `users.info`, `users.lookupByEmail`, `usergroups.list`, `usergroups.users.list` and `conversations.history`, and interactive replies such as `chat.postEphemeral`, `chat.responseURL` and `views.update` (`views.open` is never retried or backed off, since its trigger ID expires after 3 seconds) | Only the method itself backs off. Channel processing continues. Until the window has passed, calls to the method wait for it, or fail fast if it ends after the caller's deadline or the `maxRateLimitErrorWaitTimeSeconds` retry budget. Cached lookups serve the last known (stale) value instead |

The deadline of each rate limited method is stored in the cache store under `<cacheKeyPrefix>rate-limit-gate:<method>`. With a shared Redis cache store (`Server.WithCacheStore` and `Manager.WithCacheStore`) and the same `CacheKeyPrefix`, the API and all Manager instances share the backoffs, so a 429 seen by one instance backs off the method in all of them. Without a cache store, each instance uses an in-process store. The global gate is shared through Redis when the Manager uses a `RedisChannelLocker`.

Slack lookups are cached in the same cache store, and are shared the same way:

| Lookup | Fresh for | Stale value kept for |
|---|---|---|
| Channel info (`conversations.info`) | `channelInfoCacheTtlSeconds` (default 300) + up to 20% jitter; `channelNotFoundCacheTtlSeconds` (default 60) for unknown channels | 24 hours |
| User info (`users.info`) | 1–2 hours | 24 hours |
| User by email (`users.lookupByEmail`, for email mentions) | 1–1.2 hours; 5 minutes for unknown addresses | 24 hours |
| User group handles (`usergroups.list`, for user group handles) | 1–1.5 hours | 24 hours |
| Channel members (`conversations.members`), user group members (`usergroups.users.list`) | 1–1.5 minutes | 1 hour |

A stale value is only served while the method is backing off, when a call fails with a rate limit or transient error, or when the caller's context deadline passes (e.g. the 5 second channel name lookup timeout during a slow Slack response). It is not served when the context is cancelled. With a 5 minute channel info TTL, each channel causes about one `conversations.info` call per 5 minutes in total, well below Slack's limit for the method (about 50 per minute).

Each channel manager keeps the channel name in memory, and looks it up at most once per `channelInfoCacheTtlSeconds` (once per minute after a failed lookup). A failed lookup keeps the last known name, so a rate limit never blanks the channel name on issues. The API refreshes the info of channels with alerts in the last 12 hours every `channelInfoRefreshIntervalSeconds` (default 300). The refresh interval must not be longer than the channel info cache TTL, so that refreshes are served from the shared cache, and only the first refresh after the TTL has expired calls Slack.

| Setting | Default | Range | Description |
|---|---|---|---|
| `SlackClientConfig.ChannelInfoCacheTTLSeconds` | 300 | 10–86400 | How long channel info is cached |
| `SlackClientConfig.ChannelNotFoundCacheTTLSeconds` | 60 | 1–3600 | How long a `channel_not_found` result is cached |
| `APIConfig.ChannelInfoRefreshIntervalSeconds` | 300 | 10–3600 | How often the API refreshes the info of recently used channels. Must not exceed the API's `ChannelInfoCacheTTLSeconds` |

Zero means the default for all three. Use the same channel info TTL in the API and the Manager.

The metrics `slack_api_rate_limited_total` (by method and group), `slack_api_backoff_total` (calls that waited for or were rejected by a method backoff) and `slack_client_cache_requests_total{result="stale"}` show which methods are rate limited, and are shown in the Slack API Health row of the Grafana dashboard.

### Duplicate Post Prevention

Creating a Slack post can fail in a way where the post may still have been created, for example after a timeout, an HTTP 5xx response, or a Slack `fatal_error`/`internal_error`. Such posts are not retried. Instead, the issue is marked as having a pending post, and the post is looked up in the channel history (`conversations.history`) before a new one is created. If found, the post is adopted by the issue, and any duplicates are deleted. Duplicates are always deleted, even if they have thread replies, since a duplicate is never the issue's post and would otherwise be left untracked in the channel. If not found within 30 seconds, a new post is created. If the channel history cannot be read, a new post is created after 10 minutes. Issues with a pending post are not archived until the post is resolved, and deleting their post (e.g. to re-post with escalation mentions) or moving them to another channel is postponed until it is resolved.

The channel history is read once per channel for all pending posts in a channel update cycle, and the result is reused for 10 seconds by all lookups in the channel. A failed read is not retried for 30 seconds. If the read fails because the channel has too many messages since the start of the lookup window, only lookups with the same or a longer window wait for the retry, so that one old pending post does not block newer ones. A post is only assumed to not exist if the history was read after the 30 second grace period. A failed read only fails the issues with a pending post, and does not cut the channel update cycle short, unless the error affects all Slack calls (e.g. an invalid token). Rate limit, transient and `missing_scope` errors from the history read do not cut the cycle short. A failed database save before a post is created (see below) always cuts the cycle short.

The same mechanism covers crashes: before a post is created, the issue is saved to the database as pending (write-ahead). If the process crashes after the post is created, but before the issue is saved with the post ID, the post is found and adopted when the issue is next processed. Since the post call (including rate limit and transient error retries) may still be running when the write-ahead is saved, the pending time of a write-ahead is set to when the post may have been created at the latest: now, plus the HTTP timeout, plus the larger of `maxRateLimitErrorWaitTimeSeconds` and `maxTransientErrorWaitTimeSeconds` (140 seconds with the defaults). The grace period and the 10 minute limit are measured from that time. If the crash happened before the post was created, a new post is therefore created after the max call duration plus the 30 second grace period. This costs one extra database write per created post. Moved issues are stored in the target channel with a write-ahead pending post as well, so that if the target channel lock expires during the move, the target channel waits for (and adopts) the post created by the move, rather than creating a post of its own. Time spent waiting for a free Slack API concurrency slot is not covered. Once a moved issue is stored in the target channel, the move is complete: if the final save fails, the target channel finds and adopts the post.

The grace period is compared across manager instances (e.g. a moved issue is posted by the source channel's instance, and looked up by the target channel's instance), so the clocks of all manager instances must be synchronised, e.g. with NTP. A clock difference of more than 30 seconds can cause a post to be created again.

To make posts identifiable, every issue post carries [message metadata](https://docs.slack.dev/messaging/message-metadata) with event type `slackmgr_issue` (or `slackmgr_issue_deleted` for posts that were updated to look deleted) and the issue ID as payload. Message metadata is visible to all users and apps in the workspace, so it contains nothing but the opaque issue ID.

The `slack_pending_posts_total{result}` metric counts posts with an unknown outcome (`pending`) and how they were resolved (`adopted`, `not_found`, `expired`, `duplicate_deleted`). `lookup_failed` counts failed channel history reads (once per read, not per pending issue).

### Admin Controls

Actions that change an issue's state — resolving, muting, terminating — require admin rights, preventing accidental or unauthorised changes in busy shared channels. Admins can be defined globally (effective across every channel Slack Manager manages) or scoped to a specific channel, and membership can be specified by individual Slack user ID or by Slack user group. In a direct message (see [Alert Routing to Single Users](#alert-routing-to-single-users)), the recipient is an admin. Non-admins can still react with `:eyes:` to signal they are investigating, keeping everyone able to participate without granting broad permissions.

A channel can instead let every member resolve, mute and terminate issues with reactions, with `allMembersCanHandleIssues: true` in its `alertChannels` entry in the manager settings. This covers the reactions only: moving issues into the channel and webhooks restricted to channel admins still require admin rights.

```yaml
alertChannels:
  - id: C1234567890
    allMembersCanHandleIssues: true
```

## Architecture

```
External Systems → API Server → Alert Queue → Manager → Coordinator → Channel Manager → Database + Slack
                                                                   ↑
Slack Events ────────────────────────────────→ Socket Mode ────────┘
```

### API Server (`restapi`)

- REST server on port 8080 accepting alerts
- Endpoints: `POST /alerts`, `POST /prometheus-alert`, `POST /alerts-test`, `GET /mappings`, `GET /mappings/match`, `GET /routes`, `GET /routes/match`, `GET /channels`, `GET /ping`, `GET /openapi.yaml`
  - `GET /` redirects (HTTP 302) to `APIConfig.RootRedirectURL` (`rootRedirectUrl`), e.g. a web UI on the same host, so that the API's base URL can be opened in a browser. Opt-in: without it, `/` answers HTTP 404
  - Unknown paths get HTTP 404, and methods a path does not support get HTTP 405 with an `Allow` header, both with a JSON error body
  - `POST /alert` and `POST /slackalert[s]` are deprecated aliases for `POST /alerts`, kept for legacy clients
  - `GET /mappings` returns the routing rules and the strict alert types: `{"rules":[{"name", "description", "owner", "alertType", "equals", "hasPrefix", "matchesRegex", "channel", "matchAll"}], "strictAlertTypes":[...]}`. Clients that match route keys themselves must also consider `alertType` and `strictAlertTypes`, or they may match rules that the API would not apply to their alerts
  - `GET /mappings/match?routeKey=<key>[&alertType=<type>]` returns the rule that alerts with the route key (and alert type) are routed by, with the same matching as alert routing: `{"routeKey", "alertType", "matched", "matchType", "pattern", "rule":{"name", "description", "owner", "alertType", "channel", "channelName"}}`. Other applications can use it to determine the owner of a route key. `matchType` is `equals`, `prefix`, `regex` or `matchAll` (a catch-all rule, so typically no explicit owner). `pattern` is the exact value, prefix or regular expression of the rule that matched, as listed in `GET /mappings` (the first one in the rule's list if several match; omitted for `matchAll`). No match is HTTP 200 with `matched: false`. `owner` is omitted when the rule has none (it never defaults to the rule name), and `channelName` when the Slack Manager is not in the channel. A missing or blank `routeKey` gets HTTP 400. Requires the `config:read` scope. Match results are cached (at most `config.MaxRouteMatchCacheSize` route key and alert type combinations, oldest evicted first)
  - `GET /routes` returns the routes, and `GET /routes/match?routeKey=<key>[&alertType=<type>]` the route and channel for a route key, when the server is configured with [routes](#routes). Otherwise, they return HTTP 404. Both require the `config:read` scope. The `/mappings` endpoints also work with routes, translated to routing rules: one per channel, named `<route>` or `<route>:<alert type>`, and `FALLBACK` match-all rules. `GET /mappings/match` uses the same matching as alert routing, but clients that match route keys themselves with the translated rules may get wrong results
- Channel names in `slackChannelId` and in escalation `moveToChannel` are mapped to channel IDs (for channels the Slack Manager is a member of)
- Per-channel rate limiting (see [Alert Rate Limiting](#alert-rate-limiting))
- Translates email mentions and user group handles to Slack mentions (see [Slack Mentions](#slack-mentions))
- Optional authentication and authorization with API keys or a custom authenticator (see [Authentication](#authentication))
- Optional routing of alerts to single users, as direct messages, with a pluggable recipient resolver (see [Alert Routing to Single Users](#alert-routing-to-single-users))
- Validates and enqueues alerts for the manager to process
- Logs each request once (see [Request Log](#request-log))
- A request whose client closes the connection before the response is aborted: alerts not queued yet are not queued, and are counted as `alerts_rejected_total{reason="client_closed_request"}`. Such requests are logged at debug level with status 499 (client closed request), not as server errors, and are not reported to `ErrorReportChannelID`. A cancellation while the client is still connected stays a server error (HTTP 500)

#### Request Log

Each request is logged once, when it is done, with a constant message that says what happened, and the details as fields: `client_ip`, `duration`, `method`, `path`, `status`, and when known `principal`, `error`, `reason` (the rejection reason, as in `alerts_rejected_total`), `auth_result`, `stack` (panics) and `error_report_error` (a client error report that could not be queued). A failed request is never logged a second time where the error occurred.

| Message | Level | When |
|---|---|---|
| `Request completed` | info | Status below 400 |
| `Request rejected` | info | Status 400–499, e.g. invalid input, no route, rate limited, missing credentials |
| `Client closed request` | debug | The client closed the connection before the response (status 499) |
| `Failed to queue alert` | error | Sending an alert to the alert queue failed |
| `Slack channel lookup failed` | error | Looking up the channel, or the recipient of a direct message, in Slack failed |
| `Recipient resolver failed` | error | The recipient resolver failed or timed out |
| `Channel authorization failed` | error | The channel authorizer failed |
| `Alert encryption failed` | error | Encrypting a webhook payload failed |
| `Failed to read request body` | error | Reading the request body failed |
| `Authentication failed` / `Authorization failed` | error | The authenticator or authorizer failed |
| `Panic recovered` | error | A handler panicked |
| `Request timed out` | error | The handler did not finish within 30 seconds (HTTP 503) |
| `Request failed` | error | Any other server error |

With `LogJSON`, all requests are logged with the injected logger. Without it, gin's text logger writes every request to stdout, and the injected logger only logs the requests that did not complete.

#### API specification

The REST API is described by an OpenAPI 3.1 document, [`restapi/openapi.yaml`](restapi/openapi.yaml), which is the source of truth for the API contract:

- Rendered reference: [slackmgr.github.io/core](https://slackmgr.github.io/core/) (published by the `API docs` workflow on changes to the spec)
- Served by the API at `GET /openapi.yaml` (`application/yaml`), and available in Go as `restapi.OpenAPISpec()`
- Tests check that the spec documents exactly the registered routes, that the server and spec agree on which alert payloads are valid, and that the server's responses conform to the spec. CI lints the spec with Redocly CLI (`redocly.yaml`)

### Authentication

Authentication is optional and disabled by default: all endpoints are open. Enable it with the built-in API keys, a custom `types.Authenticator`, or both:

```go
server := restapi.New(alertQueue, logger, apiCfg).
    WithSettings(apiSettings). // API keys are read from the settings
    WithAPIKeyAuth().
    WithAuthenticator(oidcAuthenticator). // optional, tried after the API keys
    WithAuthorizer(policy)                // optional, defaults to checking the principal's scopes
```

When enabled, all endpoints except `GET /ping`, `GET /openapi.yaml` and `GET /` require credentials and a scope:

| Scope | Endpoints |
|---|---|
| `alerts:write` | `POST /alerts`, `POST /prometheus-alert` (and the deprecated aliases) |
| `alerts:test` | `POST /alerts-test` |
| `config:read` | `GET /mappings`, `GET /channels` |
| `*` | All of the above |

Requests without valid credentials get HTTP 401 (with `WWW-Authenticate: Bearer realm="slackmgr"`), requests whose credentials lack the scope get HTTP 403, and a failing custom authenticator or authorizer gets HTTP 500 (fail closed), or status 499 at debug level (`result="client_closed_request"`) if it failed because the client closed the connection. Authentication failures are logged with the request (see [Request Log](#request-log)), with the field `auth_result` and never with the credentials, and counted in `http_auth_requests_total{result}`, but not reported to `ErrorReportChannelID`. The principal ID of authenticated requests is added to the request log as `principal`. Authentication is decided at startup: it cannot be disabled by a settings update.

**API keys** are configured in the API settings (`apiKeys`), and can be added, rotated and revoked at runtime with `Server.UpdateSettings` (the server keeps a validated copy of the settings, so pass them again after any change). Only the SHA-256 hash of each key is stored:

```yaml
apiKeys:
  - id: alertmanager-prod            # principal ID, logged with each request (max 100 characters, no ":")
    description: Prometheus Alertmanager in the prod cluster
    keySha256: "<64 hex characters>"  # printf '%s' "$KEY" | sha256sum, or config.HashAPIKey
    scopes: [alerts:write]
```

Generate keys with at least 32 random bytes, e.g. `openssl rand -hex 32`. Clients send a key as a bearer token (`Authorization: Bearer <key>`), or as the password of HTTP basic authentication (the username is ignored). Prometheus Alertmanager supports both (`http_config.authorization` or `http_config.basic_auth`).

**OIDC/OAuth2 access tokens** are supported by the [`oidc` plugin](https://github.com/slackmgr/plugins/tree/main/oidc) (`WithAuthenticator(oidcAuthenticator)`), e.g. for clients using the client credentials flow. Its principal IDs have the prefix `oidc:` by default (e.g. `oidc:my-client`), and API key IDs cannot contain `:`, so access rules never confuse the two (match all OIDC clients with `oidc:*`). **Custom authenticators** implement `types.Authenticator` and return a `types.Principal` with an ID and scopes, `types.ErrNoCredentials` if the request has no credentials they handle, or `types.ErrInvalidCredentials`. Combine several with `types.ChainAuthenticators`. Principal IDs must be non-empty, without leading or trailing whitespace, and at most `types.MaxClientLength` (100) characters, otherwise the request gets HTTP 401: they are used as is in access rules and client binding, never trimmed or truncated. A custom `types.Authorizer` replaces the scope check, e.g. to delegate decisions to a policy engine.

**Channel access rules** restrict the Slack channels that authenticated principals may send alerts to. They are configured in the API settings (hot-reloaded), and apply to all principals, whatever authenticator produced them:

```yaml
defaultChannelAccess: allow   # or deny: principals without a matching rule may use no channel
accessRules:
  - name: alertmanager
    principals: [alertmanager-prod, alertmanager-staging]   # exact IDs, a trailing * for a prefix, or *
    channels: [C0123456789, C0234567890]                    # channel IDs (not names), or *
```

Alerts routed to a single user (`recipientKey`) are authorized by the recipient resolver instead, see [Alert Routing to Single Users](#alert-routing-to-single-users).

If rules match the principal, the channel must be listed in one of them. Otherwise, `defaultChannelAccess` decides (default `allow`, so restrictions are opt-in per principal). The check applies to the channel of each alert after routing (whether it came from the body, the path or a route key) and to every escalation `moveToChannel`, since an escalation could otherwise move an issue into a forbidden channel. The channels are first checked for a valid format (and the escalation count for its limit), with HTTP 400 on failure, so authorizers only see well-formed channel IDs. If any alert is forbidden, the whole request is rejected with HTTP 403 before the remaining validation and rate limiting, and the alerts are counted as `alerts_rejected_total{reason="forbidden_channel"}`. A custom `Authorizer` that also implements `types.ChannelAuthorizer` replaces the rules (a failure gets HTTP 500, reason `authorization_failed`). Unauthenticated requests (authentication disabled, or anonymous in permissive mode) are not restricted. Rules are checked when an alert is received: an issue moved out of an allowed channel (by a Slack user or an escalation) keeps receiving the alerts with its correlation ID in its new channel, so a principal can update issues that started in its channels after they were moved. Any principal allowed in a channel can also update or resolve the other issues there, by correlation ID.

**Client binding** (`APIConfig.Auth.ClientBinding`) sets the `client` of alerts from authenticated requests to the principal ID, which makes insights attribution trustworthy: `fill` (default) only sets empty clients, `override` always replaces the client (so it cannot be spoofed), and `off` leaves it as sent.

**Permissive mode** (`APIConfig.Auth.Permissive`) lets requests without credentials (no `Authorization` header) through anonymously, while requests with credentials are still checked. An `Authorization` header that no authenticator accepts, e.g. an unsupported scheme or a non-JWT token with only OIDC enabled, gets HTTP 401. Use it to migrate existing clients without a hard cutover: enable authentication in permissive mode, move clients to credentials one by one, and switch to strict mode when `http_auth_requests_total{result="anonymous"}` stays at zero.

Alerts read from raw alert queues (`Server.WithRawAlertConsumer`) bypass the HTTP API, and are not authenticated: secure those queues with the access control of the queue service.

### Alert Rate Limiting

The API limits the number of alerts accepted per Slack channel with a token bucket, configured by `rateLimitPerAlertChannel` (`alertsPerSecond`, default 1, and `allowedBurst`, default 30). The tokens of all channels in a request are taken at once: if any channel has fewer tokens left than the request has alerts for it, the whole request is rejected with HTTP 429 and a `Retry-After` header (the wait until all channels have enough tokens), no tokens are taken from any channel, and no alert is queued. All alerts and channels are validated before the rate limit is checked, so a client can retry a rejected request without duplicating alerts. Only a queue error can fail a request after some of its alerts have been queued. A request with more than `allowedBurst` alerts for a single channel is rejected with HTTP 400. Accepted and rate limited requests get `RateLimit-Limit`, `RateLimit-Remaining` and `RateLimit-Reset` headers for the most constrained channel in the request, and a `RateLimit-Policy` header (IETF `draft-ietf-httpapi-ratelimit-headers-11`) describing the per-channel quota, e.g. `"channel";q=30;w=30` for the defaults. The window `w` is the time to refill an empty bucket in whole seconds (at least 1), and `q/w` is the refill rate, so clients can pace themselves without knowing the server config. Alerts read from raw alert queues (`Server.WithRawAlertConsumer`) are not rate limited.

By default (`restapi.LocalAlertRateLimiter`), each API instance has its own buckets, so with N instances a channel can receive up to N times the configured rate. To make the configured rate the total cap per channel across all instances, use the Redis rate limiter:

```go
server := restapi.New(alertQueue, logger, apiCfg).
    WithAlertRateLimiter(restapi.NewRedisAlertRateLimiter(redisClient, apiCfg.CacheKeyPrefix))
```

`RedisAlertRateLimiter` stores the bucket of each channel under `<keyPrefix>{alert-rate-limit}:<channel>`, and checks and takes the tokens of all channels of a request with a single atomic Lua script call (one round trip per request). The keys share the hash tag `{alert-rate-limit}`, so that the script works on Redis Cluster; all buckets are therefore stored on the same cluster node. It uses the Redis server time, so clock skew between instances does not matter. A key expires when its bucket is full again. All instances must use the same Redis and key prefix. Requires Redis 5 or later (or a compatible server, such as Valkey).

If the rate limit check fails (e.g. Redis is unavailable), the alerts are accepted (fail open), the error is logged, and `http_alert_rate_limiter_errors_total` is incremented. A check cancelled because the client closed the connection is not counted as a failure. The `RateLimit-*` headers are omitted for such channels.

The local rate limiter removes the buckets of channels that have been idle long enough for their bucket to be full again, so its memory use is bounded by the number of recently active channels.

### Manager (`manager`)

- Dequeues and processes alerts from the alert queue
- Groups correlated alerts into "issues" per Slack channel
- Manages issue lifecycle: creation, grouping, escalation, resolution, archival
- Handles Slack interactions (reactions, slash commands, modals) via Socket Mode
- Supports distributed deployments via Redis-backed channel locking
- Optional legacy mode (`ManagerConfig.EnableLegacyFeatures`) for clients built against the legacy Slack Manager: honours the deprecated `deletionDelaySeconds` alert field, and adds the deprecated `input` key (a copy of `plainTextInput`) to webhook callbacks

### Deployment Topology

Both packages can run in a single binary (as shown in the Quick Start), which is fine for development and low-traffic environments. In production, they should be deployed as separate services.

The API server is stateless: it validates incoming alerts, applies rate limiting, and writes to the queue. It can be scaled horizontally behind a load balancer to absorb traffic spikes, and restarted or redeployed without consequence. When running more than one instance, use `RedisAlertRateLimiter` so that the per-channel rate limit applies to all instances combined (see [Alert Rate Limiting](#alert-rate-limiting)).

The manager is stateful and long-running. It holds open Slack Socket Mode connections, maintains per-channel state in memory, owns the issue lifecycle, and coordinates distributed locking. Restarting the manager interrupts active processing, and running multiple instances requires a Redis-backed locker to prevent race conditions. Keeping the manager isolated from the API means that a spike in inbound alert volume, a bad deployment of the API tier, or a rolling restart of the ingestion layer has no effect on the manager's stability.

In practice this means the API service can be treated like any other HTTP microservice — ephemeral, horizontally scaled, CI/CD-deployed frequently — while the manager is operated more like a stateful backend: given dedicated resources, updated carefully, and kept away from the blast radius of the ingestion layer.

## Insights

Insights is an optional, queryable history of what the Slack Manager does, intended for dashboards: alert outcomes, issue lifecycle, user commands, Slack posts and periodic channel snapshots. It complements logs and metrics: metrics remain the operational view, insights are the per-channel, per-issue, human-oriented view.

### Recording

The manager records insights events when an insights sink is available. The sink is discovered from the database (a `manager.DB` that implements `storage.InsightsSinkProvider`, i.e. the [`postgres`](postgres) package with `postgres.WithInsightsEnabled()`), or set explicitly with `Manager.WithInsightsSink`. Without a sink, nothing is recorded and the cost is a nil check.

Recording never affects alert processing:

- Events are put in a bounded in-memory buffer with a non-blocking enqueue. When the buffer is full, events are dropped and counted (`insights_events_dropped_total{reason="buffer_full"}`).
- Events are built only from data already in memory. No extra database reads, Slack calls or locks.
- A single background goroutine writes events in batches, never as part of issue or alert writes.
- Sink errors and panics are recovered, counted and logged (rate-limited). After a failed write, the recorder backs off exponentially.
- At shutdown, buffered events are flushed with a hard deadline (`ShutdownFlushTimeoutMs`, default 2s).
- Lost events are reported in the event stream itself, as `insights.gap` events.

Tune or disable recording with `ManagerConfig.Insights` (`config.InsightsConfig`):

| Field | Default | Description |
|---|---|---|
| `Disabled` | `false` | Disable recording even if a sink is available |
| `BufferSize` | `10000` | In-memory buffer capacity |
| `BatchSize` | `500` | Maximum events per write |
| `FlushIntervalMs` | `1000` | Maximum wait before a partial batch is written |
| `WriteTimeoutMs` | `5000` | Deadline of a single write |
| `ShutdownFlushTimeoutMs` | `2000` | Maximum time spent flushing at shutdown |
| `ChannelStatsIntervalSeconds` | `300` | Interval between channel snapshots: at most one per channel with open issues per interval window, across all manager instances, plus a final zero snapshot when the channel becomes empty |

The API server can also record alert intake events (queued, filtered and rejected alerts) with `Server.WithInsightsSink` and `APIConfig.Insights`. This is optional; without it, rejections are still counted in the `alerts_rejected_total{reason}` and `alerts_filtered_total{reason}` metrics. Filtered and rejected alerts whose `slackChannelId` is not a channel ID (e.g. a channel name the API cannot map yet, or a channel Slack does not find) are recorded with the value in `Detail` and an empty `ChannelID`, so that intake insights are only grouped by real channel IDs.

The API server also records the alert rate limit level of each channel, as one `channel.rate_limit` event per channel and minute (per API instance), for the minutes in which the channel's rate limit was checked. The event time is the start of the minute, and its values are the lowest number of tokens left in the bucket during the minute (`rate_limit_tokens_min`: the level after each accepted request, or the level a rate limited request found), the bucket size (`rate_limit_burst`) and the number of checks in which the channel had too few tokens (`rate_limit_denied`). `Count` is the number of checks. With several API instances sharing a bucket (`RedisAlertRateLimiter`), the lowest level of a minute is the minimum over the events of all instances. Nothing is recorded for checks that failed open. To chart a channel, query `InsightsValueStats` for the channel and event type, grouped by 1-minute buckets, with `min` of `rate_limit_tokens_min`, `max` of `rate_limit_burst` and `sum` of `rate_limit_denied`. Recording adds no values to `alert.queued`: each request updates an in-memory summary per channel, and ended minutes are recorded every 10 seconds, and at shutdown.

### Clients

Every event recorded for an alert or issue carries the effective client of the alert (for issues, of the last alert): `Alert.Client` if set, else `Alert.Username`, else `unknown` (`types.Alert.EffectiveClient`). Setting `client` is optional; falling back to the username is permanent, supported behaviour. The client is only used for grouping, filtering and reporting, never for routing or Slack rendering.

- An alert without client and username is recorded as `unknown` by both the API and the manager: the manager sets `Client` to `unknown` before it applies the default post username (`DefaultPostUsername`), so the Slack Manager bot persona is never used as a client
- Issues created from Slack with the create issue command get the client `slack` (`manager.SlackCommandClient`), not the name of the Slack user
- Client error alerts posted by the API to the error report channel (`ErrorReportChannelID`) get the client `slackmgr-api` (`restapi.ClientErrorReportClient`)
- The Prometheus webhook reads the client from the `slackmgr_client` (or `slackmgrClient`) annotation, then label. A plain `client` key is deliberately not used, since it is a common metric label
- Events that do not relate to an alert or issue (channel snapshots, gap events, commands without an issue) have no client

### Events

Every event has a type and an optional reason. Events carry identifiers and classifications only, never alert content. They do include some personal data: the alert host and author, the client (which falls back to the alert username), and the Slack user ID and real name of users who run commands. These are kept for the storage retention (30 days by default in the Postgres plugin). All types, reasons and value keys are documented constants in `github.com/slackmgr/types` (`InsightsEvent*`, `InsightsReason*`, `InsightsValue*`). Key definitions:

| Concept | Definition |
|---|---|
| Issue | Always an issue with follow-up. Only issues are counted as open, alerting, resolved or archived |
| Fire-and-forget notification | An alert with follow-up disabled (including every new info alert) that creates a Slack post (`alert.fire_and_forget`). It is **not** an issue: it never produces `issue.*` events, and is never counted as open, alerting, resolved or archived, in insights or in Prometheus metrics |
| Accepted alert | Processed by the manager and acked as successful: `alert.new_issue` + `alert.fire_and_forget` + `alert.grouped` + `alert.ignored` |
| Ignored alert | Processed and saved, but intentionally without effect. Reasons: `not_newer`, `already_resolved`, `follow_up_disabled` (repeated alert for a recent fire-and-forget notification), `resolved_without_issue` |
| Dropped alert | Queued, but permanently discarded by the manager without processing: `invalid`, `missing_encryption_key`, `corrupt_issue`, `corrupt_move_mapping`, `unreadable` |
| Retried alert | Processing attempt aborted and the alert returned to the queue (not terminal): `lock_timeout`, `gate_timeout`, `slack_error`, `db_error`, `move_race` |
| Rejected / filtered alert | Refused by the API (client got an error), or discarded by the alert's own `ignoreIfTextContains` rule (API recording only) |
| Updated issue | An existing open issue changed by a new alert (`issue.updated`) |
| Resolved / reopened issue | Explicit transition by an alert or a user. Auto-resolve by timeout is implicit, and shown in `issue.archived` and in the current state |
| Escalated issue | An escalation rule raised the severity or became active for the first time |
| Archived issue | Reason is how the issue ended (`user_resolved`, `alert_resolved`, `auto_resolved`, `auto_resolved_inconclusive`, `terminated`), with lifecycle values (open time, time to resolve, time to first investigation, alert and reopen counts) |

Delivery is best effort: events can be lost (shown by `insights.gap`) and, in rare retry paths, duplicated.

### Reading

The `insights` package answers dashboard questions on top of a `storage.InsightsReader`:

```go
reader := postgres.NewInsightsReader(logger, opts...) // read-only, never runs migrations
_ = reader.Connect(ctx)
_ = reader.CheckSchema(ctx)

svc := insights.New(reader)
f := insights.Filter{From: from, To: to, ChannelIDs: channels, Clients: clients} // empty lists match all

summary, _ := svc.Summary(ctx, f)                       // all activity counts
series, _ := svc.Series(ctx, insights.SeriesQuery{Filter: f, Bucket: time.Hour,
    Metrics: []insights.Metric{{Type: storage.InsightsEventIssueCreated}}})
state, _ := svc.CurrentState(ctx, insights.CurrentStateQuery{ChannelIDs: channels, Clients: clients})
```

`Filter.Clients` and `CurrentStateQuery.Clients` select by effective client (exact match). Each open issue in `CurrentState` carries its `Client` (effective client) and `Username`.

Issues routed to single users (see [Alert Routing to Single Users](#alert-routing-to-single-users)) are in direct messages, which have no channel name. `OpenIssue` and `ChannelState` have `IsDirectMessage` (from the channel ID, so also set for older issues), and the recipient's `RecipientUserID` and `RecipientName` (empty until the manager has looked them up), so that a consumer can show "Direct message to <name>" without a Slack token. `OpenIssue` also has `RouteChannelID` (the channel of the team that owns the issue, by the routing rules), `HandoffChannelID`, and `HandedOff`. A handed off issue keeps its recipient and route channel, but is no longer a direct message. In insights events, the `channel` dimension of a direct message is one recipient. Channel snapshots (`channel.stats`) of a direct message carry the recipient as actor (`ActorID`, `ActorName`), and its name as `Detail`. `ChannelLabels` returns the latest name of each channel with snapshots in a time range, and the recipient of each direct message, so that past activity can be labelled too, also for channels and direct messages without open issues. `OpenIssuesSeries` and `AlertingIssuesSeries` are based on channel snapshots, which have no client, so they reject a filter with clients; use `CurrentState` for open issues per client.

| Method | Answers |
|---|---|
| `Summary` | Counts of all alert, issue, command, Slack post and webhook events, by reason, plus lost events. Fire-and-forget notifications are counted in `Alerts.FireAndForget` only |
| `Series` | Zero-filled time series of any event type (and reason), optionally per channel |
| `OpenIssuesSeries` | Open issues (alerting and resolved) over time per channel, from channel snapshots |
| `AlertingIssuesSeries` | Alerting issues (open, neither resolved nor info) over time per channel, from channel snapshots |
| `Breakdown` | Top-N values of a dimension, e.g. noisiest clients, route keys, hosts or correlation IDs, most active users |
| `ChannelLabels` | Latest name of each channel with activity in a time range, and the recipient of each direct message, from channel snapshots |
| `CurrentState` | Open issues (excluding fire-and-forget notifications) by channel and severity, resolved-but-not-archived, muted, investigated, escalated, moved, stale; oldest, stale and noisiest issues |
| `Lifecycle` | Time to resolve, time to first investigation, open time, alerts and reopens per issue (avg, p50, p90, p99, max); resolution mix |
| `Flapping` | Issues reopened most often |
| `MoveFlows` | Issue moves between channels, by reason |
| `IssueTimeline` / `Events` | Paginated event listings, e.g. all events of one issue |

Activity methods return `storage.ErrInsightsNotSupported` when no reader is available. A query matching more than `storage.MaxInsightsRows` (10,000) groups fails with `storage.ErrInsightsTooManyRows` rather than returning truncated results. This mainly affects `Series` with `ByChannel`, `OpenIssuesSeries` and `AlertingIssuesSeries` (one row per bucket and channel, and for `Series` also per event type, and per reason if a metric has one); use a shorter range, a larger bucket or fewer channels. `CurrentState` also works with any database (`insights.NewFromDB` or `insights.WithDB`), including those without insights support.

## Metrics and Grafana Dashboard

Both `restapi` and `manager` emit metrics through the injected `types.Metrics` implementation, with all names prefixed by `MetricsPrefix` (default `slackmgr_`). A ready-made Grafana dashboard for a Prometheus data source is available in [`dashboards/slackmgr.json`](dashboards/slackmgr.json). It covers every metric emitted by the library: alert and issue flow, open issues, Slack API health, Slack posts (including pending posts), queue processing, lock contention and DB cache, the REST API (including authentication results), alert intake and the insights recorder. If you use a custom prefix, set the dashboard's "Metrics prefix" variable (default `slackmgr_`) to match, either in the dashboard settings or with the `var-prefix` URL parameter.

Fire-and-forget notifications (alerts with follow-up disabled, including every new info alert) are not issues: they are excluded from `channel_open_issues`, `issues_created_total` and `issues_archived_total`, and counted only in `fire_and_forget_alerts_total`.

Per-channel metrics (`alerts_processed_total`, `channel_open_issues`, `issues_created_total`, `process_active_issues_duration_seconds` and the other metrics with a `channel` label) are labelled by Slack channel name. A channel manager looks up the name when it starts, in its own goroutine, so a slow lookup never delays alert routing for other channels. If the name cannot be resolved yet (e.g. while `conversations.info` is rate limited after a cold start):

- The channel's per-channel metrics are held in memory and emitted under the name at the first successful name lookup (retried once per minute), so no series with the channel ID as label is created. The channel is missing from per-channel panels until then
- If the name is still unknown after 5 minutes (e.g. the channel was deleted), the channel ID is used as label, with the held values. If the name is resolved later, the label switches to the name: counters and histograms continue under the name, the series under the channel ID keep their last value until the next restart, and `channel_open_issues` is set to 0 under the channel ID (`types.Metrics` cannot delete a series)
- A later rename of the channel does not change the label, to keep series stable
- Insights `channel_stats` events carry the last known channel name (or the channel ID if it was never resolved)

Direct messages (alerts routed to a single user) have no name: they all share the label `direct_message`, so that recipients do not create a series each. `channel_open_issues{channel="direct_message"}` is the sum of the open issues in all direct messages. The REST API uses the same label for direct messages in `http_alerts_rate_limited_total`.

## Installation

```bash
go get github.com/slackmgr/core
```

Requires Go 1.26+.

## Quick Start

```go
package main

import (
    "context"
    "log"

    redisstore "github.com/eko/gocache/store/rediscluster/v4"
    redis "github.com/redis/go-redis/v9"
    "github.com/slackmgr/core/config"
    "github.com/slackmgr/core/manager"
    "github.com/slackmgr/core/postgres"
    "github.com/slackmgr/core/restapi"
    "golang.org/x/sync/errgroup"
)

func main() {
    ctx := context.Background()

    // Your implementations of types.Logger and types.Metrics
    logger := ...
    metrics := ...

    db := postgres.New(logger,
        postgres.WithHost("localhost"),
        postgres.WithUser("postgres"),
        postgres.WithPassword("..."),
        postgres.WithDatabase("slack_manager"),
    )

    if err := db.Connect(ctx); err != nil {
        log.Fatal(err)
    }
    defer db.Close(ctx)

    // Creates or upgrades the database tables
    if err := db.Init(ctx, false); err != nil {
        log.Fatal(err)
    }

    redisClient := redis.NewClient(&redis.Options{Addr: "localhost:6379"})

    // Shared by the API and the manager: Slack lookup cache and rate limit backoffs
    cacheStore := redisstore.NewRedisCluster(redisClient)

    locker := manager.NewRedisChannelLocker(redisClient)

    alertQueue, err := manager.NewRedisFifoQueue(redisClient, locker, "alerts", logger).Init()
    if err != nil {
        log.Fatal(err)
    }

    commandQueue, err := manager.NewRedisFifoQueue(redisClient, locker, "commands", logger).Init()
    if err != nil {
        log.Fatal(err)
    }

    encryptionKey := "your-32-char-key-here-0000000000" // optional; required for webhook support

    // Start from the defaults, which fill in all required fields
    apiCfg := config.NewDefaultAPIConfig()
    apiCfg.EncryptionKey = encryptionKey
    apiCfg.SlackClient.BotToken = "xoxb-..."
    apiCfg.SlackClient.AppToken = "xapp-..."

    managerCfg := config.NewDefaultManagerConfig()
    managerCfg.EncryptionKey = encryptionKey // must match the API encryption key
    managerCfg.SlackClient.BotToken = "xoxb-..."
    managerCfg.SlackClient.AppToken = "xapp-..."

    server := restapi.New(alertQueue, logger, apiCfg).
        WithCacheStore(cacheStore).
        WithAlertRateLimiter(restapi.NewRedisAlertRateLimiter(redisClient, apiCfg.CacheKeyPrefix)). // shared by all API instances
        WithMetrics(metrics)

    mgr := manager.New(db, alertQueue, commandQueue, logger, managerCfg).
        WithLocker(locker).
        WithCacheStore(cacheStore).
        WithMetrics(metrics)

    g, ctx := errgroup.WithContext(ctx)

    g.Go(func() error { return server.Run(ctx) })
    g.Go(func() error { return mgr.Run(ctx) })

    if err := g.Wait(); err != nil {
        log.Fatal(err)
    }
}
```

## Database

| Package | Use |
|---|---|
| [`postgres`](postgres) | PostgreSQL, for production. See its [README](postgres/README.md) for options, tables and migrations |
| [`storage`](storage) | `InMemoryDB`, for tests and local development only, and the types shared by Slack Manager and its database |

You can also implement `manager.DB` yourself, see [Custom databases](storage/README.md#custom-databases). The PostgreSQL driver is then not part of your binary, since only the `postgres` package uses it.

## Plugins

The [`slackmgr/plugins`](https://github.com/slackmgr/plugins) repository provides ready-made implementations of the queue interface required by this library, and an OIDC authenticator for the REST API. Each plugin is a separate Go module versioned independently.

| Plugin | Module | Provides |
|--------|--------|----------|
| [sqs](https://github.com/slackmgr/plugins/tree/main/sqs) | `github.com/slackmgr/plugins/sqs` | AWS SQS queue consumer and webhook handler |
| [pubsub](https://github.com/slackmgr/plugins/tree/main/pubsub) | `github.com/slackmgr/plugins/pubsub` | Google Cloud Pub/Sub queue consumer and webhook handler |
| [oidc](https://github.com/slackmgr/plugins/tree/main/oidc) | `github.com/slackmgr/plugins/oidc` | OIDC/OAuth2 access token authentication (`types.Authenticator`) |

For Redis-backed queues and channel locking (used in the Quick Start above), no additional plugin is needed — these are included in this library's `manager` package.

## Slack App Setup

A `manifest.json` is included in this repository. Use it to create or configure your Slack app at [api.slack.com/apps](https://api.slack.com/apps).

The app requires the following bot token scopes: `app_mentions:read`, `channels:history`, `channels:join`, `channels:manage`, `channels:read`, `chat:write`, `chat:write.customize`, `commands`, `emoji:read`, `groups:history`, `groups:read`, `groups:write`, `im:history`, `im:read`, `im:write`, `incoming-webhook`, `reactions:read`, `reactions:write`, `users:read`, `users:read.email`, `usergroups:read`.

The `im:*` scopes, the App Home **Messages** tab, and the `reaction_added` and `reaction_removed` bot events are used for alerts routed to single users (direct messages). Reaction events are also subscribed as user events, as before.

Socket Mode must be enabled. Two tokens are required:

- **Bot token** (`xoxb-...`) — used for all Slack API calls
- **App-level token** (`xapp-...`) with the `connections:write` scope — used for Socket Mode

## License

This project is licensed under the MIT License — see the [LICENSE](LICENSE) file for details.

Copyright (c) 2026 Peter Aglen
