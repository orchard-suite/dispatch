# dispatch

The incident desk. Alerts become incidents that a person owns until the
thing is restored, with a timeline, a postmortem, and the numbers an
outcomes board reads. Read `README.md` first.

This repository is public and estate-neutral. Every name in a test, an
example, or a doc comes from the fixture world:
https://github.com/orchard-suite/hedge/blob/main/docs/fixtures.md.

## Shape

- `cmd/dispatch` is the server. One Go module, one static binary, one
  SQLite file (`modernc.org/sqlite`, WAL) under `DATA_DIR`.
- `internal/server` answers on three ports, one per kind of caller. Each is
  a platformkit `guard.Port`, shut by default: a new route is refused to
  whoever does not say who they are until its port lists it as a public
  door with why, and `TestEveryPortIsShut` walks them all. A door that
  reads a key from a body or a path calls `guard.UnknownKey` when nobody
  was given it:
  - `Session` (8080): the desk. Trusts the front door's `X-Forwarded-Email`
    and `X-Forwarded-Groups` headers, so only Traefik may reach it.
  - `API` (8081): `/v1/alertmanager`, `/v1/azuremonitor`, `/v1/incidents`,
    `/v1/outcomes`, `/v1/events`, `/v1/changes`, `/v1/change-events`,
    `/healthz`. Trusts a bearer token the desk issued or the shared secret
    in `ALERTMANAGER_TOKEN`, and nothing else; `/v1/azuremonitor` also
    trusts an action group's secure webhook token (`internal/azuremonitor`'s
    `Door`). `/api/messages` is the
    Teams bot's door and trusts only a token the bot service signed for
    the bot (`Verify` in `internal/teams`). `openapi.yaml` at the root
    describes every route but `/healthz`; `orrery.yaml` names it as the
    `spec` of both APIs, and a test in `internal/server` fails while it and
    the routes differ. Change it with the route.
  - `Status` (8082, on when `STATUS_ADDR` is set): the public status page.
    Trusts nobody and names nothing the settings did not list.
- `internal/incident` is the model: severities, states and their allowed
  moves, the grouping key, the mapping rules, the paging rule
  (`incident.Pages`), the auto-resolve rule. It has no storage and no
  transport.
- `internal/alertmanager` reads Alertmanager's webhook payload (version 4);
  its `Alert` is the desk's alert from every source.
- `internal/azuremonitor` reads an Azure Monitor action group's webhook in
  the common alert schema into the desk's alert (`budget.go` reads a Cost
  Management budget alert: its thing is its scope, its name its budget and
  month), and its `Door` checks the
  Entra token a secure webhook carries: Azure Monitor's app, from a
  tenant in `AZURE_MONITOR_TENANT_ID` (a comma-separated list; an entry
  `<tenant>=<app>` names that tenant's own app, a bare tenant takes
  `AZURE_MONITOR_APP_ID`), for that tenant's app, holding the
  `ActionGroupsSecureWebhook` role, issued and signed by that same tenant.
  `azuremonitortest` stands in for Entra in tests.
- `internal/signed` checks a JWT another service signed with a key from
  its OpenID key set (shape, RS256, time). The Teams bot's and Azure
  Monitor's doors check their claims on top of it.
- `internal/pagerduty` reads PagerDuty's Events API v2 for `POST
  /v2/enqueue`, whose credential is the body's `routing_key`, checked like
  a bearer token.
- `internal/incident/routes.go` is the routes that drop, quiet, raise, or
  rate an alert; `ops.go` is maintenance windows, heartbeats, changes, and
  leaning (which catalog relations say a thing leans on another).
  `internal/desk/ops.go` raises late heartbeats (`Watch`) and quiets events
  in a window (the outbox's hush). `internal/desk/changes.go` keeps
  changes and the suite's change events (platformkit's `change` package:
  `change.Decode`, the kinds, the types; never copy them here), and joins
  incidents to changes by catalog entity. `internal/store/changes.go` is
  their rows; `internal/changetest` builds change events for tests.
- Every change route decodes strictly: a field the contract does not name
  is refused, never dropped. A change event's sender is the token's name.
- `internal/signals` is the watch's port to signal stores: a query with
  the subject's catalog fields as parameters, its adapters (Prometheus,
  Azure Monitor's Log Analytics, and `AzurePlatform`, which reads a
  resource's platform metrics and Resource Health through Resource
  Manager in the line form `ParsePlatform` reads) and `Memory` for tests,
  the watch's settings, and `Judge`. A query's `where` picks the subjects
  it reads by their parameters, and its `above` or `below` says what is
  harm. It has no storage. Which query reads which signal for which
  subjects is the routing document's (`settings.changes.watch`), never
  code.
  `internal/desk/watch.go` starts a watch when a change is stated and
  ended and ran, or at once on a change nobody stated (`keepUnstated` in
  `changes.go`: a `change.written` with no `of`, kept as a change of kind
  `unstated` and watched for every disruption kind, its verdict to Annals
  alone, never a miss; ORC-6006), closes it when its window passes (`WatchChanges`, driven
  by `Watch`), joins incidents, raises `ChangeMissed` and, for a stated
  change, `ChangeUnwatched`, and hands each `change.observed` on.
  `internal/store/watches.go` is their rows.
- Blind is never clean: a kind the watch could not see for any reason is
  `blind`. A watch is a row before its window starts, and an observation
  is a row before it is sent; a failure is retried from the row, never
  dropped, and never fails the watch. A refusal of what the event says
  (`refused` in `watch.go`) is final: the row is kept as refused, and the
  event is never sent again.
- `internal/desk` is the logic: a webhook folds into incidents, a person
  moves one through its states, and every change is written to the
  timeline, counted, announced, pushed to the catalog, and posted to the
  annals. Opening and changing state take an `incident.Actor`: a person
  on the desk, or a system (a token's name, `alertmanager`, `dispatch`).
- `internal/store` is the SQLite schema and queries.
- `internal/outcomes` is the maths behind `GET /v1/outcomes` and the
  Components view. Its JSON is a contract: fields are added, never renamed.
- `internal/orrery` resolves a namespace to its Orrery workload and an
  Azure resource id to the entity whose `resource_id` it is (`AzureThing`;
  an incident keeps it as `Entity`, and its events are about it), pushes
  each incident as an `it_incident` entity, and walks the catalog's
  relations for what leans on what (`Leaners`, `LeansOn`), through
  platformkit's `orrery` client. The blueprint it offers matches
  `deploy/orrery-catalog/model/incidents.yaml`.
- `orrery.yaml` at the root is what this repository builds, for the estate
  that reads it: Muster reads it from the repository and writes the
  service and its APIs into Orrery. The app never describes itself; its
  Orrery source token pushes incidents only. A test in `internal/server`
  fails while a file it names (`logo.svg`, a `spec`) is missing.
- `internal/notice` is the notification model: an event, a channel, a
  subscription and what it takes, a delivery and its retry waits, and the
  body each channel kind is sent (the Teams Adaptive Card). It has no
  storage and no transport.
- `internal/outbox` takes events from any product, queues one delivery per
  channel a subscription sends it to, and delivers them, keeping each
  channel's answer and trying again on the waits in `notice.Retry`. It is
  the only place a notice is sent. A delivery is a row before anything is
  sent. The desk's incidents reach it as events through `announce`.
- `internal/teams` speaks the Bot Connector protocol for the Teams bot:
  it checks the bot service's token on every activity, signs the bot in
  with the federated workload token, posts cards into channels, lists a
  team's channels, and gets a person's token from the bot service's token
  store. `internal/teams/teamstest` stands in for the bot service in
  tests. `internal/server/bot.go` is the door: the teams the bot is in,
  and a card button, which calls the producer as the person who clicked
  and never as the bot.
- `internal/outbox/people.go` addresses events to people, groups, and
  chains: it queues one message per person per medium, sends them, and
  moves chain pages on when their wait runs out. `AcknowledgeFor` ends the
  pages an incident's events started; the desk calls it on acknowledge.
- `internal/mail` sends one letter: Microsoft Graph signed in with the
  federated workload token (never a client secret), or SMTP from
  `MAIL_SMTP_URL`. Exactly one is set. A sender answers an HTTP-like
  status so `notice.Retry` and `notice.Permanent` hold for both.
- `internal/mail`'s other half is `Inbox`: `imap.go` and `graphinbox.go`
  read a mailbox from a cursor, headers first, and mark nothing.
  `vouch.go` says whether the mailbox's own server vouched for a sender,
  `read.go` and `html.go` take the new words and the files out of a
  message, and `Machine` knows mail no person sent. `mailtest` stands in
  for an IMAP server in tests.
- `internal/answers` carries answers back to the product that asked: a
  reply by mail or chat with the event's reply token, and mail to an
  address a product registered. `door.go` is the products' doors
  (`ANSWERS_TO`) and the CloudEvent each answer is sent as; its shape is a
  contract, kept under `webhooks` in `openapi.yaml`. `answerstest` stands
  in for a product and Entra. `internal/server/answers.go` is the two
  routes, and `internal/store/answers.go` the rows.
- `internal/notice/address.go` is the directory model: targets, people
  and their own addresses (SMS number, Discord account), groups, chains
  and their steps, pages, and messages. `reach.go` is weights, threads and
  their moves, a person's rules and quiet hours, and `Person.Plan`, which
  says when each medium is sent. `mail.go` is an event as a letter.
- `internal/notice/brief.go` is what an event says in parts (`Brief`): a
  producer fills them, and each medium draws them in its own look
  (`mail.go`, `card.go`, `internal/discord`). A producer never sends a
  color or a size, and a new kind of part is a new `BlockKind` drawn by
  every medium. A letter's look is one table (`looks`), light and dark
  beside each other. Times are said in the reader's zone, else the desk's.
- `internal/store/directory.go` holds people, groups, chains, and the
  schema upgrades counted by `PRAGMA user_version`; a change to an existing
  table is a new entry at the end of `upgrades`, never an edit of one that
  shipped. `pages.go` holds pages and messages.
- `internal/server/directory.go` and `pages.go` are the People page and a
  chain page's Acknowledge. Every desk page keeps the person who opened it.
- `internal/notice/kinds.go` is the kinds a producer declares and a
  person's choice for one. `internal/store/kinds.go` keeps both.
  `internal/server/kinds.go` is `PUT /v1/kinds` and the grid on Me, and
  `chose` in `internal/outbox/people.go` is the one place a choice is
  applied.
- `internal/sms` texts through Azure Communication Services and reads
  Event Grid's posts back: texts people send (`ACK`, `ESC`) and delivery
  reports, tagged with the message's id. `internal/server/sms.go` is
  `POST /v1/sms`, behind a token made for texts, since a text acts as
  whoever's number it names.
- `internal/discord` is the Discord bot: direct messages and channel
  posts with page buttons, a channel's plain webhook, and the Ed25519
  check on every interaction. `internal/server/discord.go` is
  `POST /api/discord`; a press acts only as the person whose account it
  is.
- `internal/entra` signs an Entra app in with the federated workload
  token for one scope. Graph mail and SMS use it.
- `internal/notice/schedule.go` is schedules: layers, hours, covers,
  `OnCall`, `Shifts`, and `Gaps`. `internal/desk/schedules.go` tells
  handoffs and gaps, keeps covers, and runs snoozes; `Watch` drives it
  with the heartbeats. `GET /v1/calendar/{secret}` takes a person's link
  secret in the path, checked against its hash, since calendar apps send
  no bearer token.
- `internal/desk/response.go` is running an incident: roles, merges,
  links, status updates and followers, action items' Vantage items
  (`internal/vantage`), and rooms. `internal/server/rooms.go` opens a
  room as a Teams channel through Graph, signed in as the bot's app.
- `internal/assist` is the assistant, asking Claude through the Ion
  engine's `ion prompt` (the image carries the engine and the Claude Code
  CLI): one-run writing and a bounded, read-only investigation that keeps
  every tool call as numbered evidence. Its tools are an MCP server on the
  loopback interface; each call names its investigation. `ASSIST_BACKEND`
  (`claude-code` or `api`) is the only difference between a subscription
  and an API key. `internal/desk/assist.go` asks it
  on a person's behalf and keeps its answer. It holds no reader of its
  own: an investigation's data tools are the read tools the hub's tool
  door lends (`internal/orrery/tools.go`), listed for each investigation
  and called through the one tool `hub_tool`, because Ion's allow rules
  are exact names written once at start. `internal/server/mcp.go` is
  `POST /mcp` on the official MCP Go SDK: its reads, and `mcp_act.go`
  its changes, which act only as a personal token's person.
- `internal/server/templates/layout.html` is the desk's shell (the rail
  grouped by job, the on-call pill, Open incident, the command menu) and
  `desk.js` its one script: regions marked `data-live` with an id swap in
  place when `GET /live` (`live.go`, server-sent events over
  `store.Mark`) says something changed, posts happen in place, clocks
  count, and keys and the command menu read `data-key` and `data-cmd`.
  `names.go` turns an address into a name and initials; a page shows
  people only that way. Settings are places (`settings_pages.go`), and
  their lists change a row at a time (`settings_rows.go`).
- `internal/config` is the routing document; `internal/desk/config.go`
  checks a whole document before applying any of it, and exports one.
  `cmd/dispatch/cli.go` is `dispatch export` and `dispatch apply`.
- `internal/seal` seals a channel's URL with `SECRET_KEY`.
- `internal/notify` posts the older single JSON webhook on open and on state change.
- `internal/annals` posts each open and state change to Annals
  as one event, through platformkit's `annals` client, when `ANNALS_URL`
  and `ANNALS_TOKEN` are set. Its `event_key` is the timeline entry's id.
  A post runs in its own goroutine; a refusal or failure is logged and
  dropped, never retried, and never fails the change.
- `internal/metrics` is the desk's own metrics. Their names are a contract
  with the deployment; do not rename one without changing the dashboard
  and alerts.
- The shared plumbing comes from platformkit (`github.com/orchard-suite/platformkit/v3`):
  `door` gates the session port on the front door's person and roles and
  checks `Origin` on changes, `telemetry` is the JSON logger, the OTLP
  export, `dispatch.build_info`, the process metrics, and the instrumented
  HTTP on both sides, and `faro` is the browser relay behind
  `POST /api/telemetry`. Do not copy any of it back into this repository.
- `deploy/orrery-catalog` is the incident blueprint an estate's catalog
  imports; nothing in `deploy/` is applied from this repository.

## Rules

- Never let a header set identity on the API port, never accept a bearer
  token on the session port, and never add a route that skips either check.
- Every change on the session port checks `Origin` against `PUBLIC_URL`.
- A bot card's button acts only as the person who clicked, with their own
  token from the token store, on a producer `BOT_ACTS_FOR` lists, and only
  with the path and body the event itself carried. The bot never calls a product as
  itself.
- Only an alert that pages (`incident.Pages`) opens or reopens an
  incident; any other alert is a notice. Most notices are not incidents.
  Only an alert that pages raises an incident's severity, and only a
  person lowers one. A rise is announced as `incident.escalated`.
- An incident's events carry its alerts' labels as `labelFromAlerts` in
  `internal/desk/desk.go` says (the leading alert is `incident.Leading`),
  and the README's Notifications section names that rule. Change both
  together.
- A resolved alert never resolves an incident by itself. A person does,
  or one of the two machine rules in `internal/incident/model.go`:
  `ShouldAutoResolve` (an info incident with auto_resolve on, when its
  last alert resolves) and `ShouldResolveQuiet` (any incident alerts
  opened, once its alerts have been quiet for the settings' quiet window).
  Keep machine resolution to those two rules, and have each write why on
  the timeline.
- The status port's only writes are follow, confirm, and unsubscribe;
  following mails a confirm link and nothing more until it is used, once a
  day to an address and at most `FollowsAnHour` in all. A link in a mail
  shows a button and changes nothing by itself: mail servers open links.
- A token has a purpose (`store.Purpose`): what products use, or one door
  alone. `tokenFor` is the one check. A door that changes who is told, or
  that acts as a person by what the body says, takes a purpose of its own.
  A personal token acts through `actor`, never a name from the body, and
  `VerifyToken` holds it to its person: on People, and on the desk within
  `PersonTokenLife`.
- The status page shows only what the settings and the incident's own
  `public` flags allow: named components, public titles, public notes.
  No owner, no label, no service key, no internal note. The redaction test
  in `internal/server` guards it.
- A token's secret is shown once and only its hash is stored. A channel's
  URL is sealed and never shown or logged again. `MAIL_SMTP_URL` holds a
  password: never log it or put it in an error.
- A number saved on Me needs the person's ticked opt-in, and its time is
  kept on the person (`SMSConsentAt`). A new or cleared number drops it
  (`Person.KeepConsent`); only the person gives it, never an admin.
- Graph mail and SMS sign in with the workload token only. Never add a
  client secret or access key path.
- An answer is matched to its notice only by the signed code in its reply
  address or Message-ID, never by its subject or sender.
- An answer carries no authority. dispatch says who sent it and whether the
  mail service vouched for them, and never reads what it means or acts on
  it.
- Never write to a sender the mail service did not vouch for, and never
  answer mail a machine sent. Every letter dispatch sends is marked as a
  machine's, on both senders.
- An event's reply token is its producer's secret: sealed in its own table,
  never in the event, a log, an answer from the API, or a channel's post.
- Mail that is neither a reply nor to a registered address is a person's
  own: never read past its headers, keep it, or log it.
- `MAIL_INBOX` holds a password: never log it or put it in an error.
- A Discord press is trusted only with Discord's signature over it, and
  acts only as the person whose Discord account is on their Me page.
- Acknowledging a page is a change on the session port: `Origin` checked,
  and the person is the front door's, never a link's.
- An event's producer is the token's name, never the body's word. The
  same holds for the kinds a producer declares.
- Me (`GET /me`, `POST /me`, `POST /me/kinds`) and what its page loads
  are the only session routes open to someone signed in with no desk
  role. They still need the front door's identity and the `Origin` check.
  Never show such a person anything else of the desk, and never open
  another route to them without a decision to.
- A person's choice for a kind never weakens escalation: it is not read
  for an event of weight `page`, nor for one a maintenance window
  quieted, and only the producer that declared the kind is listened to.
- The assistant reads and writes only. Never give it a tool that changes
  anything, and never let its output change an incident on its own.
  Dispatch holds no key to another system for it: data comes only through
  the hub's tool door, with a token whose role holds only `tools.read`,
  and only tools of tier `read` that the hub listed for that
  investigation are ever called. That token is a secret from the
  environment, never in a row or a log.
  Keep both locks: Ion's permissions that dispatch writes, and the Claude
  Code deny list in the managed settings (README, The assistant).
- An action item's Vantage item opens where the hub's scope tree says
  the program keeps its work, read each time. Never keep a copy of that
  map here, and never open the work anywhere else when the program names
  no work kind: say so on the incident.
- A token acts as a person only when it was made for that person on Me;
  the MCP tools that act need such a token.
- dispatch ships no app. A person is reached only through apps they
  already have, by their own rules; a page is the only weight that may
  ignore their quiet hours.
- Every routing decision and every change to how notices are routed is
  posted to Annals (`annals.Decide`); retries are not decisions.
- Logs are JSON lines on stdout. Log both branches of a decision about who
  is let in.
- Metric attributes are severity, service, source, outcome. Never a person,
  an incident id, or free text.
- No continuously repainting CSS animations.
- No em dashes or en dashes in prose. No real names or addresses in
  fixtures or docs.
- The top third of a page shows what the page is for (Orchard decision
  4030): a title, a line of facts, and a line of controls at most sit
  above it, and an alert is one line. `internal/server/page-tops.json` lists every
  page, what it is for, and where that starts, and `TestPageTops` fails
  when a change adds to a page's top or draws a page that is not listed.
  Put the addition below, in a menu, or on a line already there. A new
  page gets its `path`, `for`, and `at`, then
  `PAGE_TOPS=write go test ./internal/server -run TestPageTops`. Never raise a
  count by hand. A page over the limit names what will fix it in `owed`.

## Delivery

Agents push to main and land with `make land` (`make land BRANCH=<branch>`
from a worktree): `release-damnit land` runs the config's check, `make
check`, on the tree that lands and signs a landing proof the release
verifies. CI runs the same check on every pull request and before every release, then
versions every `feat` and `fix`, tags it, and builds
`ghcr.io/orchard-suite/dispatch:<version>` for `linux/amd64`, signed with
cosign. Never edit `VERSION`, the manifest, or `CHANGELOG.md` by hand.

Last, the release moves the branch `released` to its commit, fast-forward
only, once everything it publishes is signed (`released.yml`). An estate
deploys the version `VERSION` names at that branch.

## Checks

```bash
make check
```

Run it before every commit; `make land` runs it again and signs its proof, and CI runs it on
every pull request and release.
It needs Go (see `go.mod`). `make run` starts
a local server on 8080, 8081, and 8082 with `local-secret` as the shared
secret and `data/` as the data directory.
