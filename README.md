# t10 Collab

Multi-tenant task and work item collaboration service for the t10 platform.

## Project Description

**t10 Collab** is a lightweight, dedicated Go microservice with PostgreSQL persistence that enables team members and AI agents within a tenant to coordinate work items. It manages the full lifecycle of tasks, assignments, collaborative offers, comments, shared backlogs, and real-time activity feeds with complete tenant isolation.

### Key Capabilities

- **Work Item Management**: Full lifecycle tracking of work items—including creation, assignments, collaborative offers, status transitions, transfers, and closures.
- **Agent Integration via MCP**: Exposes a Model Context Protocol (MCP) server at `/mcp` allowing AI agents to read (`work:read`) and write (`work:write`) work items using delegated caller grants.
- **Safe Delegation & Offers**: Handles multi-party assignments and temporary offers with automatic expiration and successor handoffs when members depart.
- **Real-Time Notification Feeds**: Keyset-cursor notification streams (`GET /v1/notifications`) to keep clients and agents updated on status changes and assignments.
- **Zero Business Logic Bleed**: Operates strictly within tenant boundaries, delegating identity and org verification exclusively to `auth-server`.

## Status

Built and in use. Workbench is its client, and agents reach it over MCP at `/mcp`. [`docs/design.md`](docs/design.md) describes it as built, [`docs/workflows.md`](docs/workflows.md) covers work group workflows, [`docs/api.md`](docs/api.md) is the API reference for routes, agent tools and the events it posts, and [`docs/development.md`](docs/development.md) is for developers changing it.

### Changes from the design

| Design says | Built | Why |
| --- | --- | --- |
| `GET /v1/notifications?after=` with no ordering column | The cursor is `<xid>.<seq>`, and reads stop at the oldest running transaction | IDs are random, and a plain sequence skips a transaction that commits late |
| Delete: creator | Delete: any owner | A creator could otherwise hide work they've handed to someone else |
| Pending offers end when an item closes | They also end on delete and assignment, and a transfer ends the sender's other offers | A stale offer could otherwise take an item from its new owner |
| Sends can't be retried safely | `send` takes an optional `client_ref` | A retry after an assignment would fail, because the sender no longer owns the item |
| Reopening isn't limited | Moving out of `cancelled` needs the right to cancel | A collaborator could otherwise undo an owner's decision |
| `priority` values aren't defined | `low`, `normal`, `high` | |
| Unowned items are only reached by the last owner leaving | `POST /v1/work-items` also takes `unowned: true` with `work_group_id` | A shared backlog needs a way to start one |
| Delete: creator | The creator can still delete an unowned work group item | It's nobody else's work, and nobody could delete it otherwise |
| A `departures` table records who was handled | No table. Each sweep works out what an item needs from its owners and offers | A record of who was handled stops retries, and skips anyone who's reinstated and leaves again |
| A declined item stays with its sender, and offers never expire | Offers holding a departed owner's item expire after 14 days, and a successor's decline sends the item to the queue | The item could otherwise wait on someone who has left, forever |
| The sweep offers an item to the creator even if an offer is pending | A live offer is left in place, and the sweep moves on only if it fails | One pending offer already fills the slot |
| Suspended owners and departed work group owners have no way out | They get the queue too, with `GET /v1/admin/departures/work-groups` and `POST /v1/admin/departures/work-groups/{id}/owner` | Their work could otherwise never be moved |
| `GET /v1/work-groups/{id}` isn't listed | Added, with members | A client has no other way to read them |
| Removing or demoting a work group's last owner isn't covered | Refused with `409 last_list_owner` | A work group with no owner can't be managed |
| Changing a link to another unit isn't covered | The old unit's members become `manual`, the same as clearing | Nobody loses access by surprise |
| Agents get `work:send` and `work:delete` tools, outside default grants | An assistant acting for a person has no such tools; only an agent teammate, acting as itself, sends, accepts, declines, claims and advances | The design's open question recommended read and draft only for assistants. Fewer tools means less for injected text to reach |
| Delegated tokens use the API like any caller | Routes still refuse them, and only `/mcp` takes them, except that an agent teammate's token with audience `t10-collab` reaches an item's file routes | One action can't tell `PUT /v1/admin/settings` from an ordinary write, so `work:write` would reach settings for an admin's agent. File bytes don't belong in a tool result |

The first three, and the four on departures, come from the design review. `docs/design.md` now describes departures as built.

## Run it

Start `auth-server`'s stack and add the sample accounts, then:

```sh
docker compose up -d --build
go run ./cmd/testclient
```

The auth stack has to include the prerequisite changes, and its setup has to have run once since, so that the `t10-collab` service account exists.

`testclient` signs in with the auth service's dev password grant and walks through declining, accepting, assigning, notifications, work groups, unit links, manager visibility and tenant isolation.

## Agents

`POST /mcp` offers these tools, and `agent-pi` connects with `auth: "grant"`:

| Action | Tools |
| --- | --- |
| `work:read` | `work_describe`, `work_search`, `work_get`, `work_people`, `work_history` |
| `work:propose` | `work_propose`: drafts the person confirms in Workbench |
| `work:act` | `work_act`: a task of the person's own, which they can undo for a day |
| `work:write`, `work:send` | Agent teammates' own tools, for a run whose principal is an agent account: see [docs/api.md](docs/api.md#agent-tools-mcp) |

- Tools call the same services as the routes, so an agent can do no more than its person.
- A write records the grant in `events.actor_grant_id`, and the event shows it as `actor_grant_id`.
- A result is JSON inside one `<module_record>` tag, which `agent-pi`'s prompt treats as data. Other people's text can't close the tag, because JSON writes `<` as `\u003c`.
- A grant with constraints is refused, because none are defined here yet.
- Listing needs no token, because `agent-pi` lists at startup with no user. The list holds nothing about a tenant.

To turn it on, deploy `auth-server` first, because `agent-pi` asks for what `clients.yaml` allows. Then set these on `agent-pi`:

```sh
COLLAB_MCP_URL=http://t10-collab:8082/mcp
GRANT_ACTIONS=agent:use,work:read,work:propose,work:act
GRANT_AUDIENCES=agent-pi,t10-collab
```

A conversation keeps the grant it opened with, so one from before this change has no access to the tools. A new conversation does.

## Test

```sh
make db-up     # a throwaway Postgres on 55432, shared by every t10 repo's tests
make test-db   # every test against it, one package at a time
```

Tests need a throwaway Postgres, because they drop the `collab` schema. `make test` runs without one, and the database tests skip.

## Layout

| Package | Owns |
| --- | --- |
| `internal/workitems` | Items, status, owners, collaborators, comments, links, files |
| `internal/types` | Item types modules declare, see [`docs/types.md`](docs/types.md) |
| `internal/ontology` | The ontology over tasks, work groups, comments and offers, see [`docs/ontology.md`](docs/ontology.md) |
| `internal/offers` | Sending, accepting, declining, withdrawing |
| `internal/workgroups` | Work groups, their members and their unit links |
| `internal/sweep` | The 15-minute job: team-linked work groups, moving work from people who leave, and deleting deleted items' files |
| `internal/policy` | Every access rule, tenant settings, and the SQL filter for "items this user can see" |
| `internal/activity` | Item history and in-app notifications |
| `internal/roles` | Who administers collab: tenant admins, and holders of `work:admin` from `auth-server` |
| `third_party/t10-modkit/people` | Org reads from the auth service. They fail closed |
| `internal/server` | HTTP routes, with the required action declared on each one, and the agent tools in `mcp.go` |
| `verifier` | Copied from `auth-server`, which has no remote to import from. Keep the two identical |
| `docs/openapi.yaml` | The API. A test keeps it in step with the routes |

This service meets the module contract in `../contracts/module/README.md`. `permissions.yaml` is its entry in the auth service's permission catalog: one permission, `work:admin`, which makes a member collab's admin without tenant admin rights, and a "Task administrator" template. The workspace deploys a copy as `deploy/k8s/catalog/collab/collab.yaml`; keep the two the same. Clients find it through `GET /v1/module`, and `GET /internal/v1/attention` answers only `t10-notify`'s service token.

A forbidden item answers `404`, the same as a missing one. A caller who can see an item, but can't do what they asked, gets `403`.

## Contact

Questions, feedback or commercial enquiries: [hi@tacten.ai](mailto:hi@tacten.ai).

## License

Apache License 2.0. See [LICENSE](LICENSE).

Shared org reads, IDs and pagination now come from `t10-modkit`. Until its first published release, this repo carries a source snapshot under `third_party/t10-modkit` so standalone builds require no sibling checkout. The workspace `scripts/check-modkit.sh` checks snapshot parity.
