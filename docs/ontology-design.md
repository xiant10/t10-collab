---
title: "Collab on the ontology: design"
audience: contributor
kind: design
status: current
summary: "Why collab serves the ontology as it does: objects over the services, item types as the tenant layer, action tiers, assistant and teammate tools, drafts in Workbench and the undo list."
---

# Collab on the ontology: design

## Context

What exists in t10-collab today (`a469976`):

- **One policy package.** `internal/policy` decides every read and write. `policy.VisibleSQL(tenant, user)` is the read rule as a SQL predicate, used by every work group before paging. Manager visibility and `participants` types are part of it.
- **Services, not handlers.** The routes and the MCP tools call the same services:
  - `workitems.Service` (`Create`, `Get`, `List`, `Update`, `AddLink`, `Transition`, comments);
  - `offers.Service` (`Send`, `List`, accept, decline, withdraw);
  - `workgroups`.
- **Items carry a `version`.** A stale write answers `409 version_conflict`.
- **Typed items.** Modules push item types (`PUT /internal/v1/types/…`) with fields, states, moves and a visibility profile, tailored per tenant.
- **17 tools at `/mcp`**, on its own MCP server, not t10-modkit's `module` package, under `work:read`, `work:write` and `work:send`. Six of them are teammate-only. An assistant acting for a person can create, update, comment and link directly today, and drafts a send as a "suggestion" (`suggested_to`, `suggested_note`, `suggested_at` on the item).
- **Workbench** shows suggestions as "Ready to send" on Home (`modules/collab/HomeRows.tsx`) and on the task page. It already carries the web kit's `ontology.ts` and `ontology-ui.tsx`, unused.
- **Who holds what.** The assistant runtimes hold `work:read,work:write` (auth-server `clients.yaml`, t10-agents `ti`, t10-quickstart), and agent teammates and automations hold `work:send` too (t10-automations).
- **t10-modkit** reaches collab as a snapshot in `third_party/t10-modkit`, with `ontology`, `ontology/proposals` and `ontology/undo`.

The user's direction: no compatibility to keep before the first release, and the result should be clean and friendly to use.

## Goals / Non-Goals

**Goals:**
- Collab serves the ontology and passes the conformance suite. `collab:work_item:…` references resolve under collab's own access rules.
- An assistant has one set of tools for collab, the generated ones, like for every module, and one way to change things for a person: draft, or a create they can undo.
- One kind of draft in t10, confirmed in one place in Workbench, for every module.

**Non-Goals:**
- Item types as object types of their own.
- Workflow stages as actions.
- Notifications as objects.
- Changing what agent teammates may do as themselves.

## Decisions

### 1. Objects over the services, scope in SQL

Each object type's `Search` builds one SQL query: `policy.VisibleSQL` for scope, then the ontology filter compiled to SQL on whitelisted columns, then the sort, `(sort value, id) > cursor`, and `LIMIT n+1`. `Get` is the service's `Get`, which answers not-found for a hidden item. `View` maps the item, adding the caller-relative facts below.

*Alternative:* page `workitems.Service.List` in memory. Rejected: a tenant's items aren't small like one rep's book, and `List`'s cursor is its own.

### 2. Where an item stands belongs to the item

The hand-written `work_get` added pending offers, who's working and the latest mention. These become `work_item` properties:
- `relation`: the caller's strongest tie, one of creator, owner, collaborator, recipient, work group member or manager;
- `pending_offers` (integer);
- `working` (integer).

`relation` is filterable, so the views `owned`, `collaborating`, `claimable` and `reports` are searches (`relation eq owner`, …). The generated `work_get` then answers everything the old one did, and the old one can go. `moves` (a typed item's transitions the caller may take) is the actions list itself: the library opens the type's transitions from the item's state, `work_item.move`'s `Open` narrows them to those the caller's relation takes from the type the row already holds, its entry lists them as `open.move`, the library refuses any other step with those as `allowed`, and with none open the move is `wrong_state`. A step with `agent: "never"` is never open to an assistant.

### 3. Item types are the tenant layer

The core declares `work_item.type` and `work_item.state` as enums without values. The tenant layer gives:
- the tenant's types (`GET /v1/types`'s set) and the union of their states;
- each type's fields as properties named `<type with _>__<field>`: a string with options is an `Enum`, a number a `Decimal`, and the rest `Text`, `Integer` or `Boolean`;
- their steps are transitions of `state`, each with its type as `variant`, and `work_item.move`'s `move` picks one (`transition: "state"`). It was a label parameter taking the union of the steps' IDs until add-ontology-transitions (core version 5): the value decides where the item ends up, which a label promises it doesn't.

`tenant.revision` is a counter collab keeps (`collab.type_revision`, migration `0014`), bumped in the same transaction as any change to a type or a tenant version of one.

*Alternative:* one object type per item type. Rejected: the core must be the same for every tenant and declared in code, and types are data modules push at run time.

### 4. Tiers follow collab's rule

| Action | Over | Tier | Why |
| --- | --- | --- | --- |
| `work_item.create` | `Service.Create` with the item's `client_ref` as the idempotency key | `undoable`, 24 h | The person's own task: an assistant may make it, and the person can take it back. Undo soft-deletes it; `undo_conflict` once someone else is on it, it's on a work group, or it was sent |
| `work_item.edit` | `Service.Update` (title, description, due, priority) | `propose` | Others on the item see the change |
| `work_item.set_status` | `Service.Update` (status) for an untyped item | `propose` | Same |
| `work_item.move` | `Service.Transition` for a typed item | `propose` | `move` picks a transition of `state`, held to the item's open ones by the library before apply and to its `to` after, as ledgermod's stage is |
| `work_item.comment` | the comment service | `propose` | Everyone on the item is told at once, so it can't be undone |
| `work_item.link` | `Service.AddLink` | `propose` | Others see it |
| `work_item.send` | `offers.Service.Send` | `propose` | A hand-off the person confirms and the recipient accepts. It isn't access control, so it's not `restricted`; it replaces the suggestion |

Accept, decline, claim, delete, cancel and work group administration stay with people's routes and teammates' tools. They aren't actions, so no assistant can draft them. Each action's revision is the item's `version`, and its `Available` asks the policy the route asks. Which kind of item an action is for is declared instead: `set_status` has `when: {type in [collab.task]}` and `move` `when: {type not_in [collab.task]}`, so describe shows it and a refusal carries `needs` (add-ontology-refusal-details, core version 4). The library refuses a stale revision before any action runs; `edit`, `set_status` and `move` also hand the version to the service, which compares it under the item's lock. A comment, link or send doesn't conflict with a concurrent edit, so for those the library's check is enough.

### 5. Assistants and teammates get different tools

The MCP server lists the generated tools (`reg.Tools()`, run with collab's caller) plus `work_people` and `work_history`. The teammate-only set grows to include `work_create`, `work_update`, `work_comment` and `work_link`, since a teammate acts as itself and nobody would confirm its drafts. The old `work_get` also told a teammate its workflow stage and a typed item's moves, which the generated `work_get` can't carry, so a teammate-only `work_workflow` keeps them. A teammate's tools take an ID or the reference the generated tools answer.

The work group is the same for every caller, as the contract's suite requires: a teammate's tools say "For agent teammates only", and refuse anyone else with a message to draft through `work_propose`.

Grants:
- **Assistant runtimes:** `work:read,work:propose,work:act`, dropping `work:write`.
- **Teammates and automations:** `work:read,work:write,work:send`.

Collab's tools reach agents as a fixed `TOOL_SERVERS` entry in ai-gateway, not as a catalog module, so its `permissions.yaml` gets no `agent` block (the workspace's `check-module-agents.py` would then require every runtime to hold every action, teammates' and assistants' alike). The grants are set where each runtime takes them: auth-server's `clients.yaml`, agent-pi's and the `ti` agent's `GRANT_ACTIONS`, t10-quickstart.

The ontology routes refuse delegated tokens, as everywhere.

### 6. Suggestions become drafts

Migration `0014` drops `suggested_to`, `suggested_note` and `suggested_at` and their check. The `/suggestion` route, `work_suggest`, Home's "Ready to send" row and the task page's suggestion banner go. A suggested send is a `work_item.send` proposal in `collab.ontology_proposals`.

### 7. Workbench: one drafts section, and drafts on their record

Home gains a shell-level section, not a collab row. It uses the web kit's `OntologyClient.load()` and `proposals(module)` for each module whose manifest lists `ontology`, and draws each draft as a card built from the kit's helpers with `RefChip` for the record. The kit's `ProposalCard` shows a person reference as its raw ID and has no stale state, so the shell draws its own card:
- **Confirm** calls `confirm`;
- **`stale_revision`** shows the message and "Confirm anyway" (仍然确认) with the current revision;
- **Dismiss** calls `dismiss`;
- a person in a draft (`auth:user:…`) is named by the first module with a `PersonName` component; collab provides one from its directory, so the shell names no module.

Workbench's proxy mapped `/api/modules/<id>/x` to `/v1/x`, while the kit's client writes `/api/modules/<id>/v1/x`, so the proxy also takes a path that already names the version.

The task page filters collab's drafts by `object` and shows them above activity. The cards' words come from Workbench's zh catalog, which its i18n test holds. The section answers per module, so one that's down is named, not fatal.

### 8. "Done for you": undo a person can find

The preview found that nothing in Workbench let a person undo the task their assistant made: the undo ID is in `work_act`'s tool result, and the agent contract's `tool.finished` carries no result to clients. So undo is listed the way drafts are, by the framework, for every module:

- t10-modkit `ontology` serves `GET /v1/undo`, the caller's applied actions still undoable. An undo entry records the agent when an agent applied it through `_act` (migration `ontology_undo_0004`), and `UndoStore` gains `OpenUndos`. That changes a library interface, so it's t10-modkit v0.4.0.
- The contract and the conformance suite gain the route: after the suite's undoable apply the entry is listed, and after its undo it isn't.
- Workbench's Home shows **Done for you** (已为您完成) under **For you to confirm**, with entries an agent made, each with Undo (撤销); a record's page shows those about it. A confirmed draft isn't listed: the person decided it.
- `ti`'s instructions say to use `_act` when an action can be undone, without asking, and to draft everything else without asking: the preview's `ti` drafted the create because its instructions said to ask before any change.

### 9. What an agent sees: links, names, variants

Added by the workspace change `agent-ontology-tools` (t10-modkit v0.6.0).

- **`about` beside `subject`.** An item's subject was already a reference to another module's record, but declared a `string`. Retyping it would need a new `api_version`, so `about` is added as a reference to any record (`"to": "*"`), filterable on the existing index, and `subject` stays.
- **Item-type fields as variants.** `work_item` names `type` as its `variant_by`, and each `<type>__<field>` property carries its type as `variant`, so an agent knows which fields apply to which item. The names stay flat, so clients don't change.
- **Names from a minute's cache.** Collab keeps no copy of member names. Its `Titles` hook reads members through the org client and keeps each name for 60 seconds, so a page of answers costs at most one read per member a minute.
- **Counting in SQL.** `work_item` counts with the same scoped query as its search, capped at 1,001. Work groups, comments and offers use the library's count, paging their light search, because they stay small per person.
- **An agent undoes only what an agent did.** `work_withdraw` reaches the same undo as the route, and the item's history records the agent in the deletion's detail.

### 10. More ways to ask, and how drafts ended

Added by the workspace's OpenSpec change `improve-ontology-for-agents` (core version 6). Every type opts into t10-modkit's extra operators (`Ops: search.All`), since all four already search through `ontology/search`. Columns that keep `''` for none (`description`, the subject reference) are mapped through `NULLIF`, so `exists` and `ne` see them as missing. `work_item` gains `owner_count`, counted in SQL beside the access policy, because "unassigned" has no single property in collab: a task's owners are a link. Offers gain a `Count`, so hand-offs count by state as items count by status. Closed drafts and the agent's describe come from the library and need nothing of collab.

### 11. How the module rules hold

- **One module, one database:** collab's objects, drafts and undo entries are in schema `collab`.
- **Nothing reads another's tables:** a subject reference such as `sales:deal:…` is stored as a string and resolved by its own module; Workbench resolves drafts' records through each module's routes.
- **Network-only:** Workbench uses the proxies, assistants the gateway.
- **No module name in shared code:** the drafts section is generic over every module with the feature.
- **The snapshot:** collab uses its t10-modkit snapshot.

## Risks / Trade-offs

- **[Assistants lose direct writes]** → that's the rule collab states, now held. A create stays direct, with undo; everything that touches others waits for one tap, in one place.
- **[`relation` is per caller]** → it's computed in the same query as the scope, so a search's page and cursor stay stable for the caller. Its values are fixed in the core.
- **[Tenant-layer field names are long]** → they're for agents and generic clients. Workbench's task page keeps drawing typed fields from `GET /v1/types` as today.
- **[The `ti` assistant's Home context uses `work_list` counts]** → it moves to `work_search`, and its picks change to fit the search answer, tested in t10-agents' config test.
- **[Breaking changes across six repos]** → each lands with its tests, in the order tasks give: collab first, then the runtimes and agents, then Workbench.

## Migration Plan

1. t10-collab: ontology, tools, migration `0014`, docs; `make ci` with the suite.
2. Grants and agents: auth-server `clients.yaml`, t10-agents, t10-quickstart, t10-automations docs.
3. Workbench: drafts section, task page, the suggestion UI removed.
4. The local cluster previews with `kubectl set image`, checked end to end. The overlay is pinned only on the user's approval.

## Open Questions

- Should the drafts section also show in the shell's bell, as a count? It's left out here, and Home is enough to start.
