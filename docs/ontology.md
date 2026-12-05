---
title: "Collab's ontology"
audience: consumer
kind: reference
status: current
summary: "What t10-collab serves through the ontology contract: tasks, work groups, comments and offers under collab's access policy, item types as the tenant layer, and actions an assistant drafts or takes."
---

# Collab's ontology

Collab serves the workspace's ontology contract (`contracts/ontology/README.md`), so any app or agent reads and acts on tasks the same way as on every other module's records. A reference such as `collab:work_item:wi_3c1…`, which a sales help request stores once sent, resolves here for whoever may read the task, and for nobody else.

The core descriptor is pinned in [ontology.json](ontology.json). `internal/ontology` declares it over collab's own services, with t10-modkit's `ontology` package serving the routes and generated tools.

## Objects

Every read applies collab's one access policy (`internal/policy`) in SQL before sorting and paging, as the routes do. The filter, sort, cursor and free text beside it come from t10-modkit's `ontology/search`, over a map of the properties collab can query to their SQL, so collab pages as every module does: by the sort property, then by ID, both in the sort's direction. Anything the caller can't read answers `404` and is left out of searches and resolves.

| Type | Reads for | Holds |
| --- | --- | --- |
| `work_item` | Its creator, owners, collaborators, the recipient of a pending offer, members of its work group, and a manager of an owner as the tenant's manager visibility allows. An item of a `participants` type reads only for its creator, owners and pending recipient | `title`, `description`, `status`, `priority`, `deadline`, `type`, `state`, `list`, `subject`, `about`, `creator`, `created_at`, `updated_at`; `overdue`, `due_soon`; and for the caller `relation`, `pending_offers`, `working` and `comment_count`. Links: `owners`, `collaborators`, `comments`, `offers` |
| `work_group` | Its members | `name`, `archived`, `role` (the caller's), `created_at`. Links: `items`, `members` |
| `comment` | Whoever reads its item | `body`, `author`, `item`, `created_at` |
| `offer` | Its sender, its recipient, and the item's owners | `item`, `from`, `to`, `mode`, `note`, `state`, `created_at`, `responded_at` |

A work item's revision is its `version`. It implements `t10:HasDeadline` and `t10:Commentable`.

**Where a task stands.** `relation` is the caller's strongest tie: `owner`, `creator`, `collaborator`, `recipient`, `work_group_member`, or `manager` for a read only a manager makes. A search filters on it, so "my tasks" and "my overdue tasks" are searches:

```json
POST /v1/objects/work_item/search
{"filter": {"and": [{"property": "relation", "op": "eq", "value": "owner"},
                    {"property": "deadline", "op": "lt", "value": "2026-11-27T09:00:00Z"}]},
 "sort": {"property": "deadline"}, "limit": 20}
```

`overdue` (open and past due) and `due_soon` (open and due within a day) say the same for a client that can't put the time in a filter, such as a fixed greeting variable: "my overdue tasks" is also `relation eq owner` and `overdue eq true`.

`working` counts the agent teammates told about the task in the last 15 minutes that haven't acted since; it can't be filtered or sorted on. A search sorts on the core's properties, not on type fields.

**What a task is about.** `about` is a reference to any record (`"to": "*"`), such as `sales:deal:d1`: the item's subject. "Which tasks are about this deal" is a search with `about eq` its reference. `subject` holds the same reference as text, for clients from before `about`.

**Names, text and counts.** Each object's `titles` names what its references point at: members (`auth:user`) by their display name, read through collab's org reads and kept for a minute, and the work groups and tasks the caller may read. A member no longer active in the tenant goes unnamed. `q` finds text in a work item's `title` and `description` (its `text_search`), or a work group's `name`, after the access policy. Every search answers `total`, counted in SQL with the same policy and filter, up to 1,000.

**Named searches and notes.** `work_item` declares notes for agents (mine is `relation eq owner`, unassigned is `owner_count eq 0`, counts use `count_by`) and five named searches an assistant or a client runs with `named`: `mine` (owned, not done or cancelled, soonest due first), `unassigned`, `overdue`, `due_soon` and `by_status` (counts only). A filter given beside `named` narrows it, and collab's access policy applies as to any search.

**More ways to ask.** Every type takes `ne`, `not_in`, `exists` and `or` beside the base operators (its `filter_ops`), and `"$me"` on a reference to a member, such as `creator`. A missing value matches `ne`, `not_in` and `exists false`; an empty description, about or subject counts as none. "Unassigned" is `owner_count eq 0`, "not done" is `status not_in ["done"]`, and "no due date" is `deadline exists false`. Work items and hand-offs also count by value: `{"count_by": "status", "limit": 0}` answers how many of the caller's tasks have each status, within the same access policy, with no page.

Each property a model tends to misread carries a `description`: `relation`, `status` and `state`, `type`, `working`, `pending_offers`, `overdue`, `due_soon`, `subject` and `about`, an offer's `mode` and `state`, a work group's `role`, and the parameters `due` (which sets `deadline`), `clear_deadline`, `send`'s `to` and `mode`, and `move`.

## Item types are the tenant layer

The [item types](types.md) a tenant has are its tenant layer:

- `work_item.type` takes their IDs, beside the built-in `collab.task`;
- `work_item.state` takes their states, and `value_info.state` has one entry per state of each type, with the type as `variant` and the type's own label for it, since two types may share a state's ID under different labels;
- each type's fields are properties named for the type, with its dot as an underscore: `sales.presales`'s `when` is `sales_presales__when`. A string field with options is an enum, a number a decimal, and the rest text, integer or boolean. Each carries `variant`, its type's ID, under `work_item`'s `variant_by` `type`, and its title as its `description`. They're on items of that type only;
- each type's steps are transitions of `work_item.state`, with the step's ID, label, `from` and `to`, the type as `variant`, and `agent: "never"` for a step closed to assistants. `work_item.move`'s `move` picks one (`transition: "state"`), so the tenant layer adds no values to it.

A stored type that would break a rule of the layer is left out of it, the descriptor is `partial`, and collab logs the tenant, the type and the rule; pushing such a type is refused.

The layer's revision counts every change to a type or a tenant's version of one.

## Actions

Collab's rule is that an assistant acting for a person reads and drafts, and only the person sends. Each action calls the service its route calls, under the policy check that route makes.

| Action | On | Tier | Does |
| --- | --- | --- | --- |
| `work_item.create` | (creates) | undoable, 24 h, idempotent | A task the person owns, which nobody else sees until they share or send it. Undo deletes it, and answers `undo_conflict` once someone else owns it, follows it, was sent it or commented on it, or it's on a work group |
| `work_item.edit` | `work_item` | propose | Title, description, priority, due date (`due`, or `clear_deadline`) |
| `work_item.set_status` | `work_item` | propose | `todo`, `doing`, `done` or `cancelled`, for a plain task (`when`: `type` in `collab.task`). Only its creator or an owner cancels |
| `work_item.move` | `work_item` | propose | A step of its type from its state, for a typed item (`when`: `type` not in `collab.task`). `move` picks a transition of `state`: the library opens those from the item's state for its type, narrowed to the steps the caller's relation takes, names them as `open.move`, refuses any other with `not_allowed` and those as `allowed`, and checks that the item ends at the step's `to`; with none open it's `wrong_state`. A step closed to assistants is the person's only |
| `work_item.comment` | `work_item` | propose | A comment everyone on the task is told of |
| `work_item.link` | `work_item` | propose | An https link to where its work is |
| `work_item.send` | `work_item` | propose | Send it to a colleague: assigned down the person's reporting line, an offer to accept otherwise |

Accepting, declining, claiming, deleting and work group or settings administration aren't actions, so no assistant can draft them: people do them in the app, and agent teammates with their own tools.

What an assistant made through `work_act` is listed for the person at `GET /v1/undo`, with the agent, until it's undone or the day is over. Everything an assistant did through `work_act` in the last 7 days, undoable or not, is at `GET /v1/done`, with its undo ID while it can still be undone: Workbench shows it under **Done for you**, with Undo where it can.

A draft is confirmed under the person's rights at the time. One whose task changed since answers `stale_revision`, and Workbench offers to confirm it anyway with the current revision. Drafts and undo entries live in collab's own schema (`collab.ontology_proposals`, `collab.ontology_undo`, `collab.ontology_replays`, `collab.ontology_done`).

## Agent tools

An assistant acting for a person has the generated `work_describe` (with no input, collab's types; with `types: ["work_item"]`, tasks in full with the tenant's item types, fields and steps folded in), `work_search`, `work_get` (with each link's total and first 5 objects), `work_links`, `work_propose`, `work_activity` (its drafts, how drafts ended in the last 7 days, and what it did), `work_withdraw` (undo what it made through `work_act`, or withdraw a draft, which reads as `withdrawn`, not the person's `dismissed`) and `work_act`, with collab's `work_people` and `work_history`, under `work:read`, `work:propose` and `work:act`. An undo through `work_withdraw` names the agent in the item's history. Several changes the person asked for together, such as marking eight tasks done, are one batch: `work_propose` with a `title` and 2 to 20 `drafts`, stored only when every draft is valid. The person confirms the group with `POST /v1/proposals/groups/{id}/confirm`, which applies each draft it can and keeps the others open with why, or dismisses it with `.../dismiss`; Workbench shows it as one card. The manifest lists `auto_apply`: with `work:apply` too, which the person grants by letting their assistant act without asking, `work_act` also takes the `propose` actions, with no draft, and the event it writes has `auto_apply: true` in its detail. An agent teammate, whose run's principal is a tenant agent account, also has its own tools under `work:write` and `work:send`, such as `work_brief`, `work_advance`, `work_ask` and `work_answer`: nobody would confirm its drafts, so it acts as itself. Hand-offs and questions aren't ontology objects yet. The work group is the same for every caller; a teammate's tool refuses anyone else and says to draft with `work_propose`. See [api.md](api.md#agent-tools-mcp).

## Checks

- `internal/server/ontology_test.go`: each object equals its route's answer, strangers find nothing, a `participants` item resolves for its two people, a manager's view, paging "my overdue tasks", the tenant layer, drafts confirmed and stale, undo and its conflicts, and each action's availability against its route.
- `internal/server/conformance_test.go` runs the workspace's conformance suite, vendored in `third_party/ontology-conformance`, in `make ci`.
- `TestTheCoreDescriptorIsPinned` holds [ontology.json](ontology.json): a change to the core raises `ontology.Version`, then `UPDATE_ONTOLOGY=1 go test ./internal/server -run Pinned`.

How it was designed and why: [ontology-design.md](ontology-design.md).
