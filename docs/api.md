---
title: "t10-collab API"
audience: consumer
kind: reference
status: current
summary: "t10-collab routes, agent tools at /mcp, and the events it posts: work items, offers, work groups and types."
---

# t10-collab API

The reference for calling `t10-collab`: people's routes, admin routes, the agent tools at `/mcp`, and the events it posts to `t10-automations`. [`openapi.yaml`](openapi.yaml) is the machine-readable spec, and a test keeps it in step with the routes. [`development.md`](development.md) explains the code behind them.

## Reaching it

| From | Base URL | Token |
| --- | --- | --- |
| A browser, through workbench | `/api/modules/collab`, such as `/api/modules/collab/v1/work-items` | Workbench adds the signed-in person's token |
| Another service, or a test | `http://t10-collab:18040` on the cluster, `:8082` in its own Compose stack | A person's own access token from `auth-server` |
| An agent | `POST /mcp` | A delegated token whose grant lists `t10-collab` as an audience |
| An agent teammate's runner, for an item's files | `/v1/work-items/{id}/files…` | An agent teammate's delegated token with audience `t10-collab` |
| The t10-ops add-on | `GET /audit/work-items/{id}` | The deployment's `AUDIT_OPS_KEY` |
| A coding agent reading these docs | `POST /docs/mcp` | None. It serves the docs for people building on t10, as the workspace's [docs contract](../../contracts/docs/README.md) describes |

Every route except `/mcp`, the `/internal/v1/` routes, `/v1/runs`, `/audit/work-items/{id}` and the health checks takes a **person's own token**. `GET /healthz` answers `200` while the process runs, and `GET /readyz` `200` while Postgres answers, else `503`. The tenant and the person come from the token, never from the request. A delegated token (one an agent holds) is refused on every route with `403`, because agents reach collab only through `/mcp`. The one exception is an item's [files](#files-on-a-work-item): an agent teammate's token (its principal an `acc_` account) with audience `t10-collab` and no grant constraints reaches those four routes, reading with `work:read` and adding or removing with `work:write`, checked as the agent account under the same rules as a person. Every other route still refuses it.

## Conventions

- **JSON** both ways, with bodies up to 1 MiB, except a file's upload and download, which are the file's bytes. Times are RFC 3339.
- **IDs** carry a prefix: `wi_` work items, `ofr_` offers, `lst_` work groups, `usr_` people, `acc_` agent accounts.
- **Errors** look like `{"error": "<code>", "message": "<words for a person>"}`. See [Error codes](#error-codes).
- **Not found or forbidden.** An item the caller can't see answers `404`, the same as a missing one. One they can see, but can't change the way they asked, answers `403`.
- **Paging.** Lists take `limit` (1 to 200, default 50) and `cursor`, and return `next_cursor`, which is empty on the last page.
- **Versions.** `PATCH /v1/work-items/{id}` needs the `version` the caller read. A stale one answers `409 version_conflict`, and the client reads the item again.
- **Retries.** Item creation and sends take an optional `client_ref`. A retry with the same value returns the first result instead of acting twice.
- **Send limits.** A person may send 100 items an hour and an agent account 60. Past that, sends answer `429 rate_limited`.

## Work items

Users see these as "tasks".

| Method and path | Does |
| --- | --- |
| `POST /v1/work-items` | Create an item owned by the caller. With `send`, also send it. With `work_group_id`, put it on a work group the caller is on, and with `unowned: true` leave it there for any member to claim. `type`, `fields` and `subject_ref` make it a module's [typed item](types.md) |
| `GET /v1/work-items` | Items the caller can see. Filters: `view` (`owned`, `sent`, `collaborating`, `work_group` with `work_group`, `reports`, `claimable`, `asked`: items with a question open to the caller, `stalled`: items with an agent teammate stalled on them whose notice went to the caller), `status` (`todo`, `doing`, `done`, `cancelled`, or `open` for the first two), `q` (title contains), `due_from`, `due_before`, `type`, `module`, `subject` |
| `GET /v1/work-items/{id}` | One item, plus `can` (what the caller may do), `moves` (a typed item's transitions the caller may take now), `pending_offers`, `working` (agents expected to act on it now), `mention` (the latest comment that named the caller), `stalled` (agent teammates whose run ended with them still holding it, each with its `state`, `reason` and `stopped_by`: see [When an agent's run ends](workflows.md#when-an-agents-run-ends)) and, on a work group with a workflow, `workflow` |
| `PATCH /v1/work-items/{id}` | Change `title`, `description`, `priority`, `status`, `due_at` (null clears it) or `fields` (merged; null clears a key). Needs `version` |
| `GET /v1/types` | The [item types](types.md) in the caller's tenant, `collab.task` first, so a client can draw any item's fields |
| `DELETE /v1/work-items/{id}` | Soft delete, for any owner, or the creator of an unowned work group item |
| `GET /v1/work-items/{id}/events` | Its history, oldest first, or newest first with `order=desc`: its `next_cursor` then leads to older events. Any other `order` is `400 invalid_request` |
| `POST /v1/work-items/{id}/claim` | Claim an unowned work group item |
| `POST /v1/work-items/{id}/transition` | Take a typed item's transition: `{transition, note?, payload?, version?}`. The item read's `moves` lists those the caller may take |
| `PUT /v1/work-items/{id}/work-group` | Put an item the caller owns on a work group, or take it off with `work_group_id: ""` |
| `DELETE /v1/work-items/{id}/owners/me` | Stop being an owner. The last owner can't (`409 last_owner`) |
| `PUT`, `DELETE /v1/work-items/{id}/collaborators/{user}` | Add or remove a collaborator |
| `POST /v1/work-items/{id}/resume` | Wake the agent account holding the item, `{agent}`, with no comment: `204`, or `409 not_held`. See [Resume](workflows.md#resume) |
| `GET`, `POST /v1/work-items/{id}/comments` | Read comments, oldest first, or newest first with `order=desc` as for events, or add one: `{body, mentions?}`. `mentions` are user IDs to tell, who must be able to read the item |
| `POST /v1/work-items/{id}/links` | Add a link: `{url, title?, kind?}`, with `url` https and at most 20 per item. `kind` is `pull_request`, `commit`, `build`, `document` or `other`, guessed from the URL when left out |
| `DELETE /v1/work-items/{id}/links/{link}` | Remove a link |
| `GET`, `POST /v1/work-items/{id}/files` | List an item's files, or add one. See [Files on a work item](#files-on-a-work-item) |
| `GET`, `DELETE /v1/work-items/{id}/files/{file}` | Download a file, or remove it |

Creating an item and sending it at once:

```http
POST /v1/work-items
Authorization: Bearer <person's token>

{"title": "Renew the office lease", "priority": "high", "due_at": "2026-12-01T09:00:00Z",
 "client_ref": "lease-2026", "send": {"to": "usr_9f2…", "mode": "transfer", "note": "You have the landlord's contact"}}
```

```json
{"id": "wi_3c1…", "title": "Renew the office lease", "status": "todo", "priority": "high",
 "due_at": "2026-12-01T09:00:00Z", "creator_id": "usr_1a7…", "version": 1,
 "owners": ["usr_1a7…"], "collaborators": [], "created_at": "…", "updated_at": "…"}
```

The item stays the caller's until the recipient accepts the offer.

## Sending and offers

`POST /v1/work-items/{id}/send` takes `{to, mode?, note?, client_ref?}`. `mode` is `transfer` (the default), which gives the item away, or `share`, which keeps the sender as an owner. The service decides what kind of send it is:

| `state` in the answer | When |
| --- | --- |
| `pending` | An offer, which the recipient accepts or declines |
| `assigned` | The recipient reports to the sender, so no acceptance is needed |

A send to an agent account needs that account's intake to allow the sender, or it answers `403 not_accepting`. A send that would make the third agent-to-agent hand-off on an item with no person acting goes to the sending agent's manager instead.

| Method and path | Does |
| --- | --- |
| `GET /v1/offers?box=inbox` | Offers waiting for the caller's answer |
| `GET /v1/offers?box=sent` | Offers the caller sent |
| `POST /v1/offers/{id}/accept` | Accept, for the recipient |
| `POST /v1/offers/{id}/decline` | Decline, for the recipient, with an optional `note` the sender sees |
| `POST /v1/offers/{id}/withdraw` | Withdraw, for the sender or any owner |

An offer's `state` is one of `pending`, `assigned`, `accepted`, `declined`, `withdrawn`, `voided` (the item changed hands another way) or `expired`. Only offers holding a departed owner's item expire, after 14 days.

Accept and decline answer with the offer and `item`: the item's `status`, `state` and `version` as the answer left it. Someone who declines an item they could see only through the offer can't read it afterwards, so this is how they learn what became of it.

## Workflows

A work group may carry a workflow: stages, each with holders, that items move through. [`workflows.md`](workflows.md) has the rules.

| Method and path | Does |
| --- | --- |
| `PUT /v1/work-groups/{id}/workflow` | Set it, as a work group owner: `{stages, rounds?, lead?, auto_start?}`. A stage is `{id?, name, holders, skip_when?, on_changes?, guide?, outputs?, next?}`, where `next` is at most 4 ways, `{stage, when?}`, each to a later stage, with a `when` on each when there are two or more, and `outputs` is `{properties, order?, required?}` in the form item types' fields take, plus the kind `link`, at most 12. Bad outputs, and ways that don't always end (to a stage that isn't later, a split without a `when`, a way after the last stage, a stage nothing reaches), answer `400 invalid_workflow` |
| `DELETE /v1/work-groups/{id}/workflow` | Remove it. Items stay with their holders |
| `POST /v1/work-items/{id}/stage` | Start an item on the workflow, or, as a work group owner, put it at `stage`. Its rounds start over |
| `POST /v1/work-items/{id}/advance` | Finish the caller's stage: `{result: "pass" or "changes", note?, to?, output?}`. `changes` needs a `note`. At a stage that goes on to several ways, a `pass` names one with `to`, or answers `409 choose_way`; otherwise `to` passes over stages that may be skipped, with a `note`. A `pass` gives the stage's outputs by key, and one that doesn't do answers `400 output_invalid` with `fields`, each key as `missing`, `invalid` or `unknown`. A link output joins the item's links |
| `GET /v1/work-items/{id}/handoffs` | The item's hand-offs, oldest first: each move with its stages, result, round, who, note and output |
| `GET /v1/work-items/{id}/brief` | What a holder reads to start, in one bounded read. See [workflows.md](workflows.md#the-brief) |
| `PUT`, `DELETE /v1/work-groups/{id}/charter` | Set the work group's charter, `{text}` of at most 8 KiB, or clear it, as a work group owner |
| `PUT`, `DELETE /v1/work-groups/{id}/holding` | A plain work group member agrees to hold stages, or stops |

## Questions

An owner of an item asks a member who can read it, keeping the item. [`questions.md`](questions.md) has the rules.

| Method and path | Does |
| --- | --- |
| `POST /v1/work-items/{id}/questions` | Ask, as an owner: `{to, question}`. One open question per asker per item (`409 question_open`), 5 between two moves (`429 question_limit`); an agent asked must take work from the asker (`403 not_accepting`) |
| `GET /v1/work-items/{id}/questions` | All the item's questions, with answers. Its open ones are also `questions` on the item's read |
| `POST /v1/questions/{id}/answer` | Answer, as the one asked: `{answer}`. A question no longer open answers `409 not_open` |
| `DELETE /v1/questions/{id}` | Withdraw an open question, as its asker |

## Work groups

| Method and path | Does |
| --- | --- |
| `GET /v1/work-groups` | The work groups the caller is on, with `counts` and `has_workflow`. `archived=true` lists archived ones |
| `POST /v1/work-groups` | Create one: `{name, client_ref?, template?}`. The caller owns it. A retry with the same `client_ref` returns the work group the first call made. `template`, at most 64 characters, names the template a client made it from; collab stores it and never acts on it |
| `GET /v1/work-groups/{id}` | One work group with its `members`, `workflow` and `charter` |
| `PATCH /v1/work-groups/{id}` | `{name?, archived?, org_unit_id?, template?}`. A unit link fills its members from that org unit, and `""` clears it or the template |
| `PUT /v1/work-groups/{id}/members/{user}` | Add a member, or change their `role` (`owner` or `member`) and `team_role`, the role they fill on the team, such as `builder` (at most 64 characters; left out it stays, `""` clears it). Collab stores `team_role` and never acts on it |
| `DELETE /v1/work-groups/{id}/members/{user}` | Remove a member as a work group owner, or leave as yourself. A member who comes from the unit link answers `409 managed_by_unit` |

## People, units and notifications

| Method and path | Does |
| --- | --- |
| `GET /v1/people?q=&unit=` | Active members of the tenant by display name, people and agent teammates (`agent: true`) |
| `GET /v1/people/names?ids=` | Names for 1 to 100 member IDs, current or former (`former: true`), for showing who did what; IDs that were never members are left out |
| `GET /v1/units` | The tenant's org units |
| `GET /v1/notifications?after=` | The caller's notifications after a cursor, oldest first, with the next `cursor`. Poll about every 30 seconds |
| `POST /v1/notifications/read` | Mark some read: `{ids}` |
| `GET /v1/settings` | Tenant settings, for any member |

A notification's `target` names the record as `collab:work_item:<id>`, and its `event` is the item event that caused it.

## Admin routes

These need a tenant admin, or a member holding `work:admin` from `auth-server`.

| Method and path | Does |
| --- | --- |
| `PUT /v1/admin/settings` | `{manager_visibility, question_wait_minutes?, agent_question_wait_minutes?}`. `manager_visibility` is `none`, `direct_reports` or `all_reports`, which decides what a manager sees with `view=reports`. The waits, 24 hours and 1 hour by default, are how long a question to a person or an agent waits before it goes to the lead or the asker's manager |
| `GET`, `PUT /v1/admin/agents/{user}/intake` | Who may offer work to an agent account: `{everyone?, units?, work_groups?}`. With nothing set, only its reporting line can give it work |
| `GET /v1/admin/intake-work-groups` | Every work group by name, for picking intake work groups |
| `GET /v1/admin/departures` | Items nobody can act on, because owners left or were suspended |
| `POST /v1/admin/departures/{item}/reassign` | Give a queued item a new owner: `{to}` |
| `GET /v1/admin/departures/work-groups` | Work groups nobody can manage |
| `POST /v1/admin/departures/work-groups/{id}/owner` | Give a queued work group a new owner: `{to}` |

## Module contract

| Method and path | Does |
| --- | --- |
| `GET /v1/module` | The manifest: `id: collab`, `api_version: 1`, `action_prefix: work`, `features`, and `trigger_events`, the event kinds automations can fire on |
| `GET /internal/v1/attention?tenant=&user=&since=` | Counts for `t10-notify`'s digest, such as offers to answer, items overdue and `agents_stalled`, with no titles or names. Only `t10-notify`'s service token may call it |
| `POST /v1/runs` | How a run about one of collab's items ended, `{firing, ref, principal, tenant, state, reason, stopped_by, started_at, finished_at}`, from t10-automations' service token only. See [When an agent's run ends](workflows.md#when-an-agents-run-ends) |
| `PUT /internal/v1/types/{type}` | A module declares an [item type](types.md). Only the owning module's service token, `t10-<module>`, may call it |
| `PUT`, `DELETE /internal/v1/types/{type}/tenants/{tenant}` | The owning module tailors a type for one tenant, or puts it back on the default. See [tenant versions](types.md#tenant-versions) |
| `GET /internal/v1/events?module=&after=&limit=` | The events about a module's [typed items](types.md#telling-the-owning-module), from every tenant, for that module's service token only |
| `GET /internal/v1/groups/members/{principal}?tenant=` | The module contract's [groups](../../contracts/module/README.md#groups) feature: `{groups: [{ref, name, role}]}`, every work group the person or agent account is an active member of now, `role` `owner` or `member`. Members from a linked org unit count; archived work groups don't. Only the services in `GROUP_READERS` (such as `t10-memory`) may call it |
| `GET /internal/v1/groups/of?tenant=&ref=` | `{groups: [{ref, name}]}`: the work group a `collab:work_item:` or `collab:work_group:` reference belongs to, empty for anything else, a deleted item or an archived work group. The same callers only |

## Ontology

Collab serves the workspace's ontology contract (`contracts/ontology/README.md`) over its tasks, work groups, comments and offers, with the routes the contract names: `GET /v1/ontology`, `GET /v1/objects/{type}/{id}`, `POST /v1/objects/{type}/search`, `GET /v1/objects/{type}/{id}/links/{link}`, `POST /v1/objects/resolve`, `POST /v1/actions/{action}/validate` and `/apply`, `GET /v1/undo` and `POST /v1/undo/{id}`, `GET /v1/done`, and `GET /v1/proposals` with `POST /v1/proposals/{id}/confirm` and `/dismiss`. What it declares, who reads what, and each action's tier are in [ontology.md](ontology.md); the core descriptor is pinned in [ontology.json](ontology.json).

Drafts that agents make for a person are confirmed and dismissed at the ontology's proposal routes, `GET /v1/proposals`, `POST /v1/proposals/{id}/confirm` and `/dismiss`, and a batch's together at `POST /v1/proposals/groups/{id}/confirm` and `/dismiss` (the workspace's `contracts/ontology/README.md`).

## Files on a work item

An item holds up to 10 files: a screenshot, a spec or a log someone gives it, or a report an agent teammate hands back.

| Method and path | Who | Does |
| --- | --- | --- |
| `POST /v1/work-items/{id}/files?name=<name>` | Anyone who may edit the item | Stores the raw body as a file and answers `201` with it. `Content-Type` is ignored: the type comes from the name's extension, or `application/octet-stream` |
| `GET /v1/work-items/{id}/files` | Anyone who may read it, a manager reading a report's item included | `{"files": [...]}`, newest first, never the bytes |
| `GET /v1/work-items/{id}/files/{file}` | The same | The bytes, with `Content-Type` the file's `mime_type`, `Content-Disposition: attachment; filename*=UTF-8''<name, percent-encoded>`, `X-Content-Type-Options: nosniff` and `Content-Length` |
| `DELETE /v1/work-items/{id}/files/{file}` | The account that added it, or an owner of the item | `204`. Others who may read the item get `403`. The bytes go, and the file stops counting toward the limits at once |

Others get `404`, as for the item. A file is:

```json
{"id": "fil_9a2…", "name": "login-error.png", "size": 819200, "mime_type": "image/png",
 "sha256": "3f1c…", "added_by": "usr_51e…", "added_by_name": "Alice", "created_at": "2026-12-10T08:15:00Z"}
```

`added_by_name` is empty when the directory couldn't say.

- **Names.** The last path segment of `name` is kept, without control characters and leading dots, at most 200 characters. An empty one is `400 bad_name`. A name the caller already used on the item replaces that file, whose bytes go. A name another account used becomes `<stem> (2)<ext>`, then `(3)`, so nobody's file is overwritten by someone else.
- **Limits.** A file is at most 5 MB (`413 file_too_large`). An account's files in a tenant are at most 50 MB (`413 account_file_limit`), and a tenant's at most 1 GB (`413 tenant_file_limit`). An item holds at most 10 (`409 too_many_files`). Each message names the limit in MB. Totals count files not removed, a deleted item's included until the sweep deletes them, and hold under concurrent posts. A refused post keeps nothing.
- **Activity.** Adding, replacing and removing record `file.added`, `file.replaced` and `file.removed` in the item's events, with `file_id` and `name`. They tell nobody and wake no agent: to have an agent act on a new file, send the item or comment.
- **Deleted items.** A deleted item's files stop being listed or served at once (`404`). Their bytes are deleted 7 days later.
- **Agents.** `work_get` and `work_brief` list an item's files with `id`, `name`, `size`, `mime_type`, `added_by` (a name) and `created_at`, newest first, and never the bytes. An agent teammate's runner downloads and uploads them through these routes with its own token.

## Agent tools (MCP)

`POST /mcp` takes one JSON-RPC message per request (MCP over Streamable HTTP, with no session or stream). `initialize`, `ping` and `tools/list` need no token. `tools/call` needs a delegated token listing `t10-collab`, with the tool's action on the token and on every grant in its chain. Each generated ontology tool (`work_describe`, `work_get` and the rest) lists `_meta["t10/ontology"]`, `{"module": "collab", "tool": "<role>"}`, which ai-gateway's `object_get` reads to open a `collab:` reference; collab's own tools list none.

```http
POST /mcp
Authorization: Bearer <delegated token>

{"jsonrpc": "2.0", "id": 7, "method": "tools/call",
 "params": {"name": "work_propose", "arguments": {"action": "work_item.comment", "object": "collab:work_item:wi_3c1…", "params": {"body": "Draft is ready for review."}}}}
```

A result's text is JSON inside one `<module_record>` tag, which marks it as data for the model. A refused or failed call still answers `200`, with `isError: true` and a reason the model can read.

| Tool | Action | Arguments | Does |
| --- | --- | --- | --- |
| `work_describe` | `work:read` | none | The [ontology](ontology.md): object types, properties, actions and their tiers, with the tenant's item types |
| `work_search` | `work:read` | `type`, `filter?`, `q?`, `sort?`, `limit?`, `cursor?` | Search tasks, work groups, comments or offers, with `total` counting every match. "My overdue tasks" is `relation eq owner` and `overdue eq true`; "the tasks about this deal" is `about eq` its reference; `q` finds text in titles and descriptions |
| `work_get` | `work:read` | `ref`, `sources?` | One object, with `titles` naming the people, work groups and tasks it points at, each link's total and first 5 objects, and the actions on it and whether each is allowed now. A task also lists its `files`, newest first, without their bytes |
| `work_links` | `work:read` | `ref`, `link`, `limit?`, `cursor?` | Page one link of an object, such as a task's comments or owners |
| `work_propose` | `work:propose` | `action`, `object?`, `params` | Draft an action for the person to confirm in Workbench |
| `work_activity` | `work:read` | none | The person's drafts still waiting, and what assistants did for them in the last 7 days, with undo IDs while they last |
| `work_withdraw` | `work:propose`, and `work:act` to undo | `undo_id` or `proposal_id` | Take back what an assistant did: undo a task it made through `work_act`, or drop a draft. Never what the person did themselves |
| `work_act` | `work:act`, and `work:apply` for a propose action | `action`, `object?`, `revision?`, `params`, `request_id` | Take an action with no draft: `work_item.create`, which the person can undo for a day, and, when the person let their assistant act without asking (`work:apply`), any action `work_describe` marks `agent_applies` |
| `work_people` | `work:read` | `q?` or `ids?`, paging | Find colleagues, or name user IDs |
| `work_history` | `work:read` | `id`, paging | History, oldest first |
| `work_brief` | `work:read`, teammates only | `id` | What it needs to act on an item, in one read, its files' names included: start here |
| `work_workflow` | `work:read`, teammates only | `id` | Where an item is on its workflow, and a typed item's `moves` and `version` |
| `work_create` | `work:write`, teammates only | `title`, `description?`, `priority?`, `due_at?`, `work_group_id?`, `unowned?`, `type?`, `fields?`, `subject_ref?` | Create an item the teammate owns |
| `work_update` | `work:write`, teammates only | `id`, `version`, and fields to change | Edit fields or status |
| `work_comment` | `work:write`, teammates only | `id`, `body`, `mentions?` | Comment, telling people on the item |
| `work_link` | `work:write`, teammates only | `id`, `url`, `title?`, `kind?` | Add a link |
| `work_send` | `work:send`, teammates only | `id`, `to`, `note`, `mode?` | Send an item |
| `work_advance` | `work:send`, teammates only | `id`, `result`, `note`, `to?`, `output?` | Finish its workflow stage, giving the outputs the brief names on a pass |
| `work_ask` | `work:send`, teammates only | `id`, `to`, `question` | Ask a colleague about an item it owns, keeping the item |
| `work_answer` | `work:write`, teammates only | `question_id`, `answer` | Answer a question it's asked |
| `work_transition` | `work:write`, teammates only | `id`, `transition`, `note?`, `payload?`, `version?` | Take a typed item's transition |
| `work_accept` | `work:send`, teammates only | `offer_id` | Accept an offer |
| `work_decline` | `work:send`, teammates only | `offer_id`, `note` | Decline an offer |
| `work_claim` | `work:write`, teammates only | `id` | Claim an unowned work group item |

The work group is the same for every caller, as the ontology contract has it. A teammate's tools take an `id` or `offer_id` either plain or as the reference the generated tools answer, such as `collab:work_item:wi_3c1…`.

"Teammates only" means the token's principal must be an agent account (`acc_…`), acting on its own items under its own rights; anyone else is told to draft with `work_propose`. An assistant acting for a person reads and drafts, and the person confirms: it holds `work:read`, `work:propose` and `work:act`, and `work:apply` while the person lets it act without asking (auth-server keeps that on the grant's chain only while they do), and a teammate's run holds `work:read`, `work:write` and `work:send`. A grant with constraints is refused, because collab defines none.

## Events it posts

For each change that concerns an agent account, collab posts an event to `t10-automations`' `POST /v1/events`, at least once, with its own service token:

```json
{"events": [{
  "id": "obx_5d2…", "source": "t10-collab", "tenant": "ten_acme", "kind": "work.assigned",
  "ref": "collab:work_item:wi_3c1…", "for": "acc_7f1…", "actor": "acc_3d1…",
  "cause_grant": "grt_14b…", "cause_chain": ["grt_c86…", "grt_3c2…", "grt_14b…"],
  "hops": 1, "at": "2026-11-15T10:54:38Z"
}]}
```

| Field | Means |
| --- | --- |
| `kind` | `work.offered`, `work.assigned` (assignments, reassignments and workflow moves), `work.accepted`, `work.declined`, `work.commented`, `work_group.item_added`, `work.asked` (a question to it, or one re-addressed to it) or `work.answered` (the answer to its question) |
| `for` | The agent account it concerns |
| `actor` | Who made the change, a person or an agent |
| `cause_grant`, `cause_chain` | When an agent made it: the grant of its tool call, and that grant's chain, root first |
| `hops` | Agent sends, or agent comments if more, on the item since a person last acted. Questions and answers neither count nor reset them |

The payload holds IDs only. A run reads the item through its own tools.

## Old names

A work group was called a list until `rename-list-to-work-group`. The old names (`/v1/lists`, `list_id`, `lists`, `collab:list:`, `list_member`, `list.item_added`) are gone since `fix-team-lifecycle`: `/v1/lists` answers 404, and a tool call with `list_id` is refused as a field the tool doesn't take.

## Operators' audit

`GET /audit/work-items/{id}` answers one item's facts to the t10-ops add-on, so an operator can tell why a task an agent holds didn't move without reading collab's database. It takes only the bearer `AUDIT_OPS_KEY` and answers `404` to anything else, to an unknown item, and to every request while the setting is empty.

The answer holds IDs, stages, states and times: the item's tenant, type, status, version, owners, work group, stage and its name, round and the workflow's lead; its hand-offs (stages, result, round, by, for, time and the names of the outputs given); its questions (asker, the one asked, state and times); its offers (from, to, mode, state and times); its stall marks (agent, firing, since and who was told); and its latest 50 events (kind, actor, grant and time). It never answers a title, description, comment, note, output value, question or answer text, or charter.

collab's log lines carry the request's `trace_id` and its `tenant_id`, and an agent's tool call that carried its turn's traceparent logs under the turn's ID. Moves log `handoff`, questions `question` with their state, agent tool calls `tool call` with a `code` and the scope `needs` when refused, events for agent accounts `event posted` or `event retry`, and stall marks `agent stalled` and `agent stall cleared`. None holds what people or agents wrote.

## Error codes

| Code | Status | Means |
| --- | --- | --- |
| `invalid_token` | 401 | Missing, invalid or expired token |
| `forbidden` | 403 | The caller can see it, but can't do this; or a token that can't use this route |
| `not_accepting` | 403 | That agent account doesn't take work from the caller |
| `not_found` | 404 | Missing, or not visible to the caller |
| `invalid_request` | 400 | A malformed body, a bad field, or a bad cursor |
| `invalid_workflow` | 400 | A stage's outputs aren't valid |
| `output_invalid` | 400 | A pass's output is missing a required field, has a value that doesn't fit, or a key the stage doesn't have; `fields` names each |
| `invalid_recipient`, `invalid_unit`, `not_on_work_group`, `holder_not_accepting` | 422 | The named person, unit or holder can't be used here |
| `version_conflict` | 409 | Someone changed the item since it was read |
| `last_owner`, `last_work_group_owner` | 409 | The item or work group would have no owner |
| `already_owner`, `already_owned` | 409 | Nothing to do: they own it, or someone claimed it first |
| `item_closed`, `work_group_archived` | 409 | It's done, cancelled or archived |
| `managed_by_unit` | 409 | The member comes from the work group's unit link |
| `offer_exists`, `offer_not_pending`, `client_ref_reused` | 409 | An offer is already pending, it's already answered, or the `client_ref` was used for something else |
| `not_on_workflow`, `no_way_back`, `cant_skip`, `choose_way` | 409 | Workflow moves that don't apply |
| `question_open`, `not_open` | 409 | The asker already waits on an answer on this item; the question was answered, withdrawn or closed first |
| `too_many_links` | 409 | The item has 20 links |
| `too_many_files` | 409 | The item has 10 files |
| `bad_name` | 400 | A file's name is empty once cleaned |
| `file_too_large`, `account_file_limit`, `tenant_file_limit` | 413 | A file over 5 MB, or one that would take the account's files in the tenant past 50 MB, or the tenant's past 1 GB. The message names the limit |
| `not_for_type` | 409 | The item's type doesn't allow it, such as a work group or collaborator on a `participants` item |
| `unknown_type` | 422 | No such item type in this tenant |
| `transition_not_allowed`, `typed_item_not_on_workflow` | 409 | The item's type has no such move from its state for the caller, or its states keep it off workflows |
| `requirements_unmet` | 422 | A field, payload or note the move needs is empty |
| `invalid_type`, `type_version_stale`, `type_fixed`, `type_default_missing` | 400, 409 | On the type routes: a bad definition or tailoring, one whose tenant layer would break a rule of the ontology (the message names the rules), a version that isn't newer, a changed `visibility` or `departure`, or a tenant version with no default at its version |
| `agent_loop` | 409 | Agents have passed it on too often, and the sending agent has no manager to send it to instead |
| `rate_limited` | 429 | Too many sends this hour |
| `question_limit` | 429 | 5 questions on this item since it last moved: send it to the lead or a manager instead |
| `org_unavailable` | 503 | `auth-server` couldn't answer an org question |
| `internal_error` | 500 | Something failed here |
