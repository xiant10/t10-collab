---
title: "Team Collaboration Design"
audience: contributor
kind: design
status: current
summary: "Team collaboration as built: work items, offers, work groups and agent teammates, and why."
---

# Team Collaboration Design

Oct 31, 2026 · @Felix Liang · Rewritten Nov 14, 2026 to describe what's built

Status: built and in use. Workbench is its client (Tasks, Work groups, the task page, Home, the bell and search), agent teammates work through `/mcp`, and work groups can carry workflows. [`workflows.md`](workflows.md) covers workflows, the README lists where the build differs from the first design, and [History](#history) keeps how it got here.

## Summary

`t10-collab` is the business module where the people and agent teammates of a tenant send work to each other and manage it together. It's a small Go service with its own Postgres database, and it trusts `auth-server` for identity and org facts only.

Six decisions keep it small:

1. **People's work, not agent tasks.** A work item lasts until someone finishes it; an agent's background task lives and dies with its conversation. They share no table, ID, queue or tool name. See [Not the agent task](#not-the-agent-task).
2. **Nobody gets work without agreeing, except down the reporting line.** Between peers, a send is an offer that the recipient accepts or declines. A manager's send to someone beneath them is an assignment. A work group workflow moves items without asking only to holders who agreed: work group owners, plain members who agreed to hold stages, and agents whose admin opened them to the work group.
3. **Many owners, many collaborators.** An item can have several owners with the same rights, and others who work on it or follow it.
4. **Work groups are how a group works together.** A work group has its own members, because an org unit can't model a cross-team group. It can link to an org unit to fill those members, and carry a workflow, a route for its items.
5. **Agent teammates are members like people.** A tenant agent account can own, collaborate, sit on work groups and hold stages, under the same access rules, plus limits that keep agents from looping.
6. **One policy package.** Every route and agent tool uses the same access check, applied in the SQL query before pagination.

## Terms

Users see "task". Code, schema, API routes and tool names say **work item**, so a search for `task` in t10 code only finds agent work.

| Term | Meaning |
| --- | --- |
| Work item | One piece of work. Shown to users as a task |
| Member | A person or an agent account in the tenant. "A person" in the access rules reads as a member |
| Owner | A member responsible for an item. An item can have several, all with the same rights |
| Collaborator | A member working on or following an item. Someone who hands an item on stays as one |
| Offer | A request for someone to take over or share ownership of an item |
| Assignment | A send that needs no acceptance: a manager's to someone beneath them, or a workflow move |
| Draft | An action an assistant proposed for its person, such as a send, waiting for them to confirm. See [ontology.md](ontology.md) |
| Inbox | The offers waiting for a member's answer |
| Work group | A named group of items and the members who manage them |
| Workflow | A work group's route for its items: stages, each with holders. See [`workflows.md`](workflows.md) |
| Agent teammate | A tenant agent account, an ID starting `acc_`, working on items through `/mcp` |
| Intake | Who may send an agent teammate work: everyone, org units, or work groups |

## Not the agent task

| | Agent task (`agent-pi`, `agent-ti`) | Work item (`t10-collab`) |
| --- | --- | --- |
| Who does the work | A sub-agent in a conversation | A member, person or agent teammate |
| Lifetime | Ends with its conversation | Lasts until someone finishes it, often days or weeks |
| Stored in | The conversation | Postgres, schema `collab` |
| Visible to | The parent conversation | The members on the item, and its work group's members |
| Identifier | `t1`, unique per session | `wi_<hex>`, unique everywhere |
| Tools | `task_send`, `task_list`, `task_stop`, `task_note` | `work_*` |

- `t10-collab` never calls an agent harness, and no harness reads this database.
- Nothing here stores a task, session or conversation ID. A conversation that came from an item says so in its own metadata, and Workbench draws the chip.
- An assistant acting for a person is an ordinary caller with a delegated token: it reads and drafts, and only the person sends. An agent teammate acts as itself, through tools only it may use. Finishing an agent task never changes a work item by itself.

## Goals and non-goals

**Goals**

- Let a member send an item to another member, who accepts or declines it; let a manager assign one to someone beneath them.
- Show each member what they've received, sent, own and follow, and what's up for grabs on their work groups.
- Let a group manage items together, with shared status, comments, links, files and history, and a route through stages.
- Let agent teammates take part with their own rights, without looping and without anyone getting their work unasked.
- Keep every action attributable to a member, and to the agent grant if one acted for them.
- Keep tenants isolated by database constraints as well as code.

**Non-goals**

- Sprints, boards, subtasks, dependencies, recurring items, labels and time tracking.
- A file service or document management. An item holds a few **files** of its own (see [Task files](#task-files)), and **links**, up to 20 `https` URLs with a title and a kind (`pull_request`, `commit`, `build`, `document`, `other`), taken from the URL when left out, which nothing fetches. Documents the whole tenant reads belong to `t10-knowledge`.
- Chat: comments belong to one item.
- Push notifications, email and SMS: notifications are stored apart from delivery, so a channel can be added later.
- Work shared across tenants.
- A domain's own work, such as a property work order. That stays in its app, under its rules; see [Place in one system](#place-in-one-system).

## User flows

**Send and receive.** Ada creates an item and owns it. She sends it to Bob with an optional note; it appears in his inbox and she still owns it. Bob accepts and takes her place as an owner, and Ada stays as a collaborator; or he declines with a reason and Ada keeps it. Ada can withdraw while it's pending. An item can have several pending offers, but one per recipient, and one pending transfer per sender.

**Share ownership.** A send with `mode=share` makes the recipient an owner beside the sender. Any owner can stop owning as long as another owner remains, or the item is on a work group.

**Assign.** When the recipient is anywhere beneath the sender in the org, the send is an assignment: the recipient owns it at once. The service decides, not the client. With `transfer` the sender stays as a collaborator, with `share` as an owner.

```mermaid
stateDiagram-v2
  [*] --> pending: Owner sends to a peer
  [*] --> assigned: Manager sends to a report, or a workflow move
  pending --> accepted: Recipient accepts, ownership changes
  pending --> declined: Recipient declines, owners unchanged
  pending --> withdrawn: Sender withdraws, or item closes
  pending --> voided: Recipient leaves the tenant
  pending --> expired: Held a departed owner's item for 14 days
```

**Draft.** An assistant acting for a person reads and drafts, and only the person sends. It drafts through the [ontology](ontology.md): `work_propose` of `work_item.send`, `.comment`, `.edit` and the rest, which wait for the person in Workbench's "For you to confirm" and on the task's page. A task of the person's own it may make with `work_act`, and the person can undo it for a day, until someone else is on it. A person who lets their assistant act without asking (Workbench's Settings) gives it `work:apply`: it then sends, comments and edits with `work_act`, with no draft, and the item's history marks each such change `auto_apply`. Workbench's "Done for you" lists them from `GET /v1/done`, with Undo only for what can be undone.

**Manage together.** Any owner adds collaborators, who can edit and comment. Every member of a work group can see and edit its items. A work group item can have no owner, and any member can claim it, which gives a team a shared backlog. An owner can put an item made elsewhere, such as from a conversation, on a work group they're on, or take it off.

**Route through a workflow.** A work group owner sets stages such as Build, Review, Test and Approve. Each stage's holder passes the item on or sends it back with what to fix, and collab hands it to the next holder. See [`workflows.md`](workflows.md).

**Status.** `todo`, `doing`, `done` or `cancelled`. Anyone who can edit an item moves it between the first three, including reopening. Only the creator or an owner cancels. Closing an item withdraws its pending offers, and a closed item can't be sent.

## Architecture

```mermaid
flowchart TB
  wb["workbench<br/>Tasks, work groups, Home, bell, search"] -->|user token, module proxy| collab["t10-collab<br/>API, policy, sweep, outbox"]
  harness["agent-pi, agent-ti<br/>assistants and agent teammates"] -->|grant token, /mcp| collab
  runner["t10-runner, through workbench"] -->|teammate token, /mcp; files token, item file routes| collab
  collab -->|org reads, service token; JWKS| auth["auth-server"]
  collab -->|events about agent accounts| automations["t10-automations"]
  collab --> db[("Postgres: collab")]
```

| Concern | Decision |
| --- | --- |
| Runtime | One static Go binary, `:8082` (`18040` on the local cluster), two stateless replicas on Kubernetes, one on Compose |
| Database | Its own Postgres database and `collab` schema. Migrations are embedded and run at startup under an advisory lock |
| Messaging | No broker. Events for automations leave from an outbox table, posted at least once |
| Telemetry | OpenTelemetry, continuing an incoming `traceparent`. Spans hold no item text |

| Package | Owns |
| --- | --- |
| `workitems` | Items, status, owners, collaborators, comments, links, files, which work group an item is on |
| `offers` | Sending, accepting, declining, withdrawing, workflow moves |
| `ontology` | The [ontology](ontology.md): tasks, work groups, comments and offers as objects, and actions over these services |
| `workgroups` | Work groups, members, unit links, workflows and who holds stages |
| `policy` | Every access rule, tenant settings, and the SQL filter for "items this caller can see" |
| `activity` | History, notifications, mentions, and writing the outbox |
| `events` | Posting the outbox to `t10-automations`, at least once, with backoff |
| `people` | Cached org reads from `auth-server` |
| `sweep` | The 15-minute job: departures, team-linked work group members, and deleted items' files |
| `server` | HTTP routes with their required action, and the MCP tools |

### Who the caller is

The tenant always comes from the token's `tid`. A token with no `tid`, such as a platform admin's, is refused: platform admins get no path into these records.

| Token | Result |
| --- | --- |
| A person's | Routes, checked by `policy` |
| A delegated grant's (an assistant for a person) | Only `/mcp`, needing the tool's `work:*` action on the token and every grant, then checked as the person. Read and draft only |
| An agent teammate's | `/mcp`, as the agent account, with the agent-only tools too; and with audience `t10-collab`, an item's file routes, nothing else (see [Task files](#task-files)) |
| A service's own | Refused on member routes |

The caller's own membership is trusted from the token, which is at most 5 minutes old. An action that names another member, such as a send or adding a collaborator, checks that member with `auth-server` and fails closed. So people keep reading and editing through a short auth outage, while sending stops.

## Access rules

These live only in `policy`. List reads apply them in SQL before pagination and counts. A missing item and a forbidden one both answer `404`.

| Action | Allowed for |
| --- | --- |
| Read, comment | Creator, owners, collaborators, the recipient of a pending offer, members of the item's work group |
| Read only | Any owner's manager, if the tenant's manager visibility allows it |
| Edit fields, change status, add links and files | Creator, owners, collaborators, members of the item's work group |
| List and download files | Whoever may read the item, a manager included |
| Remove a file | The account that added it, or any owner |
| Send | Any owner. For an unowned work group item, any work group member |
| Accept, decline | The offer's recipient |
| Withdraw | The offer's sender, or any owner |
| Stop being an owner | That owner, if another owner remains or the item is on a work group |
| Claim | Any member of the item's work group, if it has no owners |
| Put on a work group, take off | An owner, onto a work group they're on |
| Add or remove collaborators, cancel | Creator, any owner |
| Delete | Any owner; the creator too, for an unowned work group item. A soft delete |
| Manage work group members, rename, archive, link a unit, set the workflow | Work group owner |
| Start on a workflow, finish a stage | See [`workflows.md`](workflows.md) |
| Reassign a queued item, give a queued work group an owner, tenant settings, agent intake | Module admin: a tenant admin, or a member whose business role grants `work:admin`, read from `auth-server` on each request |

- **Declining ends access.** A recipient not otherwise on the item can't see it after declining.
- **One owner can't remove another.** Adding an owner always goes through a send.
- **Only the reporting line skips acceptance.** A send is an assignment only when the recipient is beneath the sender, read fresh on each send, bypassing the cache. A workflow move assigns only to holders who agreed; see decision 2.
- **Units never decide the reporting line.** Only the manager chain does.
- **Module admins see only what needs them.** Tenant admins, and members whose business role grants `work:admin` (the "Task administrator" template), see the departure queue (titles and owners), tenant settings and agent intake. Collab reads `GET /v1/entitlements?module=collab` fresh on each admin request; a deployment whose catalog leaves collab out has tenant admins only. In Workbench the queue and settings are the Task admin page; agent intake stays on the teammate's page under Administration, which a tenant admin opens. Tenant admins control the org, so they can make themselves someone's manager; such changes are in auth's audit log.

### Manager visibility

Each tenant chooses whether managers can read their reports' items: `none` (the default), `direct_reports` or `all_reports`. It's read only, covers owned items only (never pending offers or items a report merely follows), is applied at request time and fails closed. Every member can read the setting, and each change is an event naming the admin. Turning it on exposes existing items, so Workbench warns the admin.

### Agent teammates

An agent account is told apart by its `acc_` ID. Its **intake** (`collab.agent_intake`, set by a module admin with `PUT /v1/admin/agents/{user}/intake`, `{everyone, units, lists}`) says who may send it work; with none, only its reporting line can. Each send to it checks intake, and so does each workflow move.

- **Agent-only tools.** `work_brief`, `work_send`, `work_accept`, `work_decline`, `work_claim`, `work_advance`, `work_ask` and `work_answer`, among others, are refused unless the principal is an agent account, with a message to draft instead.
- **Starting from the brief.** `work_brief` gives a holder the item, its work group's charter, its stage with the guide and the outputs a pass owes, the hand-off that brought it, earlier stages' outputs, its open questions and the comments since it last acted, every member's words marked as theirs ([workflows.md](workflows.md#the-brief)).
- **Questions, not mentions, to need an answer.** An owner asks with `work_ask` and keeps the item; the answer wakes it in the item's conversation. Questions have their own limits, don't count as hops, and one nobody answers goes to the lead or the asker's manager ([questions.md](questions.md)).
- **No loops.** An agent account sends at most 60 an hour and never to itself. The third agent-to-agent send with no person acting goes to the sending account's manager instead (`reason: agent_loop`). Workflow moves don't count: their rounds limit sends a loop to the lead.
- **Woken only when it's theirs.** Events about agent accounts (`work.offered`, `work.assigned`, `work.accepted`, `work.declined`, `work.commented`, `work_group.item_added`, `work.asked`, `work.answered`) leave from the outbox with the grant that caused them and a hop count, for `t10-automations` to fire on. An agent that has handed an item on is told of changes but not woken, unless a comment mentions it.
- **Names, not IDs.** An `@usr_…` or `@acc_…` in a comment that names an active member is stored as `@` and their display name.

**Where an item stands.** A single read says `pending_offers`, `working` (agent accounts expected to act that were told in the last 15 minutes and haven't), `mention` (the latest comment mentioning the caller), `questions` (who waits on whom), and with a workflow, its place on it.

## Data model

Foreign keys include `tenant_id`, so cross-tenant links are impossible. User IDs are plain text with no foreign key, since users live in `auth-server`. IDs are `prefix_<hex>`.

| Table | Holds |
| --- | --- |
| `work_items` | Title, description, status, priority, due date, creator, `work_group_id`, `stage`, `rounds`, `version`, `client_ref`, soft delete, departure queue |
| `work_item_owners`, `work_item_collaborators` | Who owns and who works on an item. An item off a work group always has an owner |
| `work_item_links` | Up to 20 links per item |
| `work_item_files` | Up to 10 current files per item, with their bytes; a removed or replaced file keeps its row without them |
| `offers` | Sends: `transfer` or `share`, `pending`, `assigned`, `accepted`, `declined`, `withdrawn`, `voided`, `expired` |
| `work_groups`, `work_group_members` | Work groups, with their charter, and their members: `owner` or `member`, `manual` or `org`, and `holds_at` for a plain member who agreed to hold stages |
| `list_workflows` | A work group's workflow as one JSON document, with each stage's outputs, a version, rounds, lead and `auto_start` |
| `handoffs` | Each move along a workflow, with its result, round, note and output; append-only |
| `questions` | Questions on items: asker, who is asked now and first, answer, state; one open per asker per item |
| `agent_intake` | Who may send each agent account work |
| `comments`, `events`, `notifications`, `outbox` | Comments; the append-only history and audit trail; one row per member to tell; events for automations |
| `tenant_settings` | Manager visibility, and how long a question waits before it's re-addressed |
| `ontology_proposals`, `ontology_undo`, `ontology_replays` | The ontology's drafts, undo entries and idempotent answers, from t10-modkit |
| `type_revision` | Counts changes to item types, as the ontology's tenant-layer revision |

**Writes.** A change, its event, its notifications and its outbox rows commit in one transaction. Each item has a `version`, and a stale write gets `409 version_conflict`. Accepting runs `UPDATE … WHERE state = 'pending'`, every change to an item's owners first locks its row, and a `client_ref` makes a retried create return the first item.

## API

Every route needs a bearer token and every work group read is paginated. [`openapi.yaml`](openapi.yaml) is the full spec, and a test keeps it in step with the routes.

| Area | Routes |
| --- | --- |
| Items | `POST`, `GET /v1/work-items` (`view=owned`, `claimable`, `sent`, `collaborating`, `work_group`, `reports`, `asked`; `q`, `status`, due range); `GET`, `PATCH`, `DELETE /v1/work-items/{id}`; `/events`; `/claim`; `/owners/me`; `/collaborators/{user}`; `/comments`; `/links`; `/files`, `/files/{file}`; `PUT /list` |
| Sending | `POST /v1/work-items/{id}/send`; `GET /v1/offers?box=inbox\|sent`; `POST /v1/offers/{id}/accept\|decline\|withdraw` |
| Work groups | `GET`, `POST /v1/work-groups`; `GET`, `PATCH /v1/work-groups/{id}`; `PUT`, `DELETE /v1/work-groups/{id}/members/{user}`; `PUT`, `DELETE /v1/work-groups/{id}/holding`; `PUT`, `DELETE /v1/work-groups/{id}/charter` |
| Workflows | `PUT`, `DELETE /v1/work-groups/{id}/workflow`; `POST /v1/work-items/{id}/stage\|advance`; `GET /v1/work-items/{id}/handoffs\|brief` |
| Questions | `GET`, `POST /v1/work-items/{id}/questions`; `POST /v1/questions/{id}/answer`; `DELETE /v1/questions/{id}` |
| People | `GET /v1/people?q=&unit=`, `GET /v1/units` |
| Notifications | `GET /v1/notifications?after=`, `POST /v1/notifications/read` |
| Settings and admin | `GET /v1/settings`, `PUT /v1/admin/settings`; departures queue under `/v1/admin/departures`; `GET`, `PUT /v1/admin/agents/{user}/intake`; `GET /v1/admin/intake-work-groups` |
| Module | `GET /v1/module` (manifest), `GET /internal/v1/attention` (service token only), and the groups feature, `GET /internal/v1/groups/members/{principal}` and `GET /internal/v1/groups/of`, for the services in `GROUP_READERS`, such as t10-memory scoping team memory |
| Ontology | The contract's routes: `/v1/ontology`, `/v1/objects/…`, `/v1/actions/…`, `/v1/undo/{id}`, `/v1/done`, `/v1/proposals…`. See [ontology.md](ontology.md) |
| Agents | `POST /mcp`: the generated `work_describe`, `work_search`, `work_get`, `work_propose`, `work_act`, with `work_people` and `work_history`; and for agent teammates only `work_brief`, `work_workflow`, `work_ask`, `work_answer`, `work_create`, `work_update`, `work_comment`, `work_link`, `work_send`, `work_advance`, `work_transition`, `work_accept`, `work_decline`, `work_claim` |

Clients poll notifications about every 30 seconds. Polling needs no broker, and SSE can be added later without changing the data.

## Task files

An item holds files: the screenshot, spec, log or CSV a person gives an agent teammate, and the report it hands back. This reverses the first design's "links only", which pointed documents at `t10-knowledge`: knowledge stays the place for documents the whole tenant reads, while task files follow the task's own access, which only collab knows. A separate file module would have to ask collab on every read and keep a copy of these rules.

**Storage.** `collab.work_item_files(tenant_id, id, item_id, name, size, mime_type, sha256, data, added_by, created_at, removed_at, replaced_by)`. The bytes are Postgres `bytea` in `data`, which only the download reads; lists never select it. At these limits that keeps things simple: the bytes back up with the rows and work across replicas with no shared volume. A move to object storage behind the same routes is a later change if tenants outgrow 1 GB. Removing or replacing a file clears `data` and sets `removed_at` (and `replaced_by`), keeping the row; a partial unique index holds one current file per name on an item.

**Access.** Through `policy`, as for links: adding needs the right to edit the item, listing and downloading the right to read it (a manager's read included), and removing is for the account that added the file or an owner. A missing item and a forbidden one both answer `404`; a reader who may not remove gets `403`.

**Limits.** 5 MB a file, 10 files an item, 50 MB per account in a tenant and 1 GB per tenant, the byte limits set by `COLLAB_FILE_BYTES`, `COLLAB_ACCOUNT_FILE_BYTES` and `COLLAB_TENANT_FILE_BYTES`. The body is read with a cap of the file limit plus one byte, before any lock is taken. Then, in one transaction, the item's row is locked (which serializes the per-item count and names), and the totals are summed under transaction-level advisory locks on the account in the tenant and then on the tenant, so two posts at once can't both pass. Totals count files not removed, a deleted item's included until the sweep deletes them, so deleting a task doesn't free space at once. A refused post keeps nothing.

**Names.** The last path segment of the name given, without control characters and leading dots, at most 200 characters, its extension kept. The same name from the same account replaces that account's file, so an agent writing `report.md` every round keeps one copy and its limits don't fill. A name another account holds is numbered, `notes (2).txt`, so nobody's file is overwritten by someone else. The type comes from the extension by a fixed table, never from the client, falling back to `application/octet-stream`. Downloads go out as `attachment` with `nosniff` and a sandboxing CSP, so nothing renders from Workbench's origin.

**Activity, not events.** `file.added`, `file.replaced` and `file.removed` go in the item's history like `link.added`, and tell nobody: no notification and no outbox row, so no agent is woken by an upload in a busy task. A person who wants an agent to act on a new file sends the item or comments.

**Deletion.** A deleted item's files stop being listed or served at once, since every file route reads the item first. The 15-minute sweep deletes their rows and bytes 7 days after the item's deletion.

**Agents.** `work_get` and `work_brief` list an item's files (`id`, `name`, `size`, `mime_type`, `added_by` as a name, `created_at`), newest first, never the bytes: base64 in a tool result would put a file into the model's context whether it reads it or not, and the tool gateway isn't a file transport. An external agent teammate's runner moves the bytes instead, with a short-lived token of its own for these routes.

**The agent-token exception.** Collab's routes refuse agent tokens, because an action can't tell a route's admin half from the rest. The item file routes are the one exception, and a narrow one: the token's principal must be an agent account (`acc_…`), its audience `t10-collab`, its grant chain unconstrained, and its chain must hold `work:read` to list and download or `work:write` to add and remove (a simulated run only reads). The caller is then the agent account, checked by the same `policy` as a person, and its grant goes on the history. Every other route still answers such a token `403`.

## When someone leaves

`auth-server` publishes no change events, so a job runs every 15 minutes under an advisory lock and reads every member of each tenant it holds work for. It decides everything from Postgres, so no row stays locked while it waits on the network, and it records nothing about who was handled: each pass works out what an item needs from its owners and offers as they stand.

| Event | Result |
| --- | --- |
| Membership `inactive` | Offers to them are voided and the sender told. They come off every work group, and the work group's workflow follows (see [`workflows.md`](workflows.md)). Their items move as below |
| Account suspended | New offers to them are refused. Items and work group places stay. An item whose owners are all suspended joins the queue, and leaves it if one returns |
| Missing from a read, or the read fails | Nothing. Only an explicit `inactive` counts as leaving |

A departed owner comes off each open item if another owner remains or it's on a work group. An item off a work group keeps its last owner until someone takes it on, moving to the first that applies: a live offer, left in place for 14 days; the creator, offered it; each departed owner's manager in turn; the module admin's departure queue. These offers come from `system:sweep` as `share` with a 14-day expiry; a decline sends the item to the queue. Lists join the queue when no active owner remains, or no active member remains while they have open items.

## Team-linked work groups

A work group can link to one org unit; the link only fills `work_group_members`, and every check still reads that table. Only the unit's direct members join. Linking reads the unit at once and fails if it can't; the sweep keeps `org` members current and never touches `manual` ones, and every owner is `manual`. Removing an `org` member by hand is refused, since the sweep would add them back. A unit that returns `404` is cleared and its members become `manual`; a failed read changes nothing. Someone who leaves a unit can keep list access for up to 15 minutes.

## Place in one system

t10 is meant to work as one system: one frame, one sign-in, one bell and search across apps ([`workbench/docs/one-system.md`](../../workbench/docs/one-system.md)). Collab is a **capability module**: by the Nov 6 decision its screens compile into Workbench rather than being an app of their own, and it meets the module contract ([`contracts/module/README.md`](../../contracts/module/README.md)).

| Part of one system | How collab takes part |
| --- | --- |
| Rail | Workbench's sections Tasks and Work groups, described in the same `nav` shape as an app's |
| Home | "Needs you" and "Waiting on others" rows from collab |
| Bell | Collab's notifications, each with a `target` (`collab:work_item:<id>`, `collab:work_group:<id>`) that opens the record's page from any module |
| Search | Task titles the person can see, through the module's `search`, which reads collab's `q` filter |
| Assistant | Agents read and draft through `/mcp`; "Send as task" turns a reply into an item; a conversation started from an item shows its chip |
| Agents on the team | Work items are how agents and people hand work to each other, as `ARCHITECTURE.md` plans |

**Work in a domain app stays there.** A property work order is assigned and tracked in Property, under its business roles; collab doesn't copy it. Collab is for work across teams and between people and agents. A task about a domain record links to its page.

**Not yet:**

- Record links that know the record: a link is a URL, so a task can't show a work order's current name or check who may see it.
- Tasks outside Workbench: Property's bell shows only Property's notifications, and the mobile app has no tasks.

## Security considerations

- **Tenant isolation:** `tid` from the verified token, backed by composite foreign keys.
- **Spam:** sending is rate limited per member; agents at most 60 sends an hour.
- **Untrusted text:** titles, descriptions, comments and notes are rendered as plain text. To an agent they arrive marked as data, so a colleague's task can't steer someone else's agent.
- **Agents:** an assistant can't send, accept or delete; an agent teammate acts only on what it owns or is offered, within its intake.
- **Sensitive content:** tokens, item text and comments are never logged.

## Open questions

- [ ] **Can one send go to several people?** One recipient today. An item can already have several pending `share` offers, so a later version could send one to each.
- [ ] **How long are closed items, soft deletes and history kept?** Depends on customer contracts, like the auth audit log.

## History

- **Oct 31, 2026:** designed as an API with no client, with these prerequisites in `auth-server`, all since built: a member list for services, display names on org reads and at registration, nearest active manager links, keeping a departed manager in the admin form, registering the `t10-collab` service account, and a copied verifier.
- **Rollout:** auth prerequisites; core items, offers, comments, history and notifications; collaborators, work groups and claiming; departures, settings, manager visibility and team-linked work groups; agents on `/mcp`, read and draft only.
- **Nov 2026:** Workbench's Tasks and work groups screens; agent teammates, intake and the outbox (`t10-agent-control/docs/tenant-agents.md`, step T2); where an item stands; links for external teammates; work group workflows; holders who agree; items moved onto lists; search. Collab then served the ontology, its assistants' tools became the generated ones, and drafts replaced suggestions (workspace change `adopt-ontology-collab`).
- **Dec 2026:** stage outputs, hand-off records, a work group's charter and the brief a holder starts from ([workflows.md](workflows.md)); questions on items with their own limits and re-addressing ([questions.md](questions.md)) (workspace change `add-team-handoffs`).
- **Dec 2026:** task files, reversing "links only" (workspace change `add-task-files`).

**Alternatives considered**

| Option | Why not |
| --- | --- |
| Build it inside `auth-server` | Identity shouldn't carry business data |
| Extend agent tasks | The confusion this module avoids: they live and die with a conversation |
| Assign directly for every sender | Anyone could put work on a colleague who never saw it |
| Let the client choose offer or assignment | A caller could skip acceptance by asking to |
| Use org units as the sharing boundary | A membership has one unit and only admins change it; work groups let people form their own groups |
| Check every request with `auth-server` | Instant revocation, but every read would depend on auth being up |
| One owner per item | People sharing the work would have to pick one name |
| Adopt Jira or Linear | A separate identity system and tenant model, and may be hard to use in China |
