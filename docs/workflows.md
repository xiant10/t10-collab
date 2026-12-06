---
title: "Work group workflows"
audience: consumer
kind: design
status: current
summary: "Work group workflows: a team's route for its items, such as Build, Review, Test, Approve, with what each stage hands on, the hand-off each move leaves, the work group's charter and the brief a holder reads."
---

# Work group workflows

Status: built, November 14, 2026; several holders, skipping and starting new items added the same day. Checked on the local cluster with three Claude Code runners (t10-agent-control's `scripts/sdlc-workflow-cluster.mjs`). A team's route for its items, such as Build → Review → Test → Approve, kept on its work group and changed there. See t10-agent-control's `docs/sdlc-team.md` for the team it was made for. Stage outputs, hand-offs, the charter and the brief were added in December 2026 (workspace change `add-team-handoffs`); questions are in [questions.md](questions.md).

## Why

An SDLC team passes each item along the same route, and sends it back to an earlier step when a check fails. Before this, the route lived only in each teammate's instructions ("then send it to Reviewer"), so:

- changing the route meant editing every teammate's instructions;
- nobody could see where an item was on the route, only who held it;
- a loop such as Builder → Reviewer → Tester → Builder ran into the agent hop limit: the third agent-to-agent send went to the sender's manager, so a failed test could never reach Builder.

## The model

A work group can have one **workflow**: stages in order. Each stage has

- a **name**, such as Review;
- **holders**: one or more work group members, people or agent teammates. The item goes to one of them: the one that held it before, so changes go back to the builder that built it, or else the one with the fewest open items on the work group, the first named on a tie;
- **on changes**: the earlier stage an item goes back to when its holder finds something, or none when the stage only passes;
- a **guide**: a short note for whoever holds it, such as "Run make e2e on the branch";
- **skip when**: when the holder before may pass the item over this stage, such as "Only docs changed", or none when it can't be skipped. Not on the first stage;
- **outputs**: the fields a pass of this stage owes, such as Build's pull request and test result. See [What a stage hands on](#what-a-stage-hands-on);
- **goes on to**: the next stage in order by default, or up to 4 **ways**, each to a later stage with a **when**, such as "it's a bug". See [Branches](#branches).

And the workflow has

- **rounds**: how many times an item may go back before it goes to the lead instead, 3 by default;
- a **lead**: the person a round too many, or a stage whose holder can no longer take it, goes to. A work group owner, the first owner by default;
- **start new items**: whether each new item on the work group starts at the first stage by itself.

An item on the work group is **on the workflow** once it's started at a stage. Its holder finishes the stage with one of two results:

| Result | The item goes to |
| --- | --- |
| `pass` | The next stage's holder, or the holder of the stage its one way goes to. Passing the last stage marks the item done. |
| `pass` with `to` a way | At a stage with two or more ways, the holder of the way's stage, which the holder picks by its "when". No note needed; the history keeps the way's "when". |
| `pass` with `to` | A later stage's holder, over stages whose "skip when" the holder judges true. The note says why; the history keeps what was skipped. |
| `changes` | The stage's "on changes" stage's holder, with the note saying what to fix. A round more. Past the rounds, the lead, off the workflow. |

A move is an assignment, not an offer: the work group's owner set the route, so the next holder needn't accept. The holder before becomes a collaborator, as with a send, so it's told but not woken until the item comes back or someone mentions it.

## Branches

A stage's ways make the workflow branch either/or: Triage goes on to Fix "when it's a bug" and to Design "when it's a feature", and Fix and Build both go on to Review, where the ways meet again. A task is only ever at one stage, so a meeting stage waits for nothing.

- Ways only go forward in the list, the last stage has none, and every stage must be reachable from the first. A save that breaks this answers `400 invalid_workflow`, so every route ends.
- At a stage with one way, `pass` goes there, over any stages between, which aren't recorded as skipped.
- At a stage with two or more ways, the place lists `ways`, each with its `when`, and no `pass`. The holder passes `to` one of them; a `pass` without `to` answers `409 choose_way`. The event's detail keeps the `when`.
- Skips walk single ways only: a pass can't skip over a stage that has to choose.
- "On changes" still names one earlier stage, so a stage where ways meet sends every item back to the same stage.

## What a stage hands on

A stage's **outputs** are at most 12 fields, in the form item types use for theirs ([types.md](types.md)): a string, integer, number, boolean or one of a set of values, plus **link**, an https URL with an optional title. Each has a title, and the stage says which are required. The same checker as item types' fields runs on save, so a bad kind, a 13th field or a required key the stage doesn't declare answers `400 invalid_workflow`. A stage saved without outputs owes none, as every stage did before.

`advance` and `work_advance` take `output`, by key. A `pass` is refused with `400 output_invalid` when a required field is missing, a value doesn't fit its field, or a key isn't one of the stage's; the answer names each, with `fields` on the route (`{"pull_request": "missing"}`) and in the message for the tool, and the item stays where it was. A `changes` needs no output. Outputs are checked against the workflow as it is at the move, so a field an owner adds mid-flight applies from the next pass; the pass form and the brief show it first.

Collab checks shape only, never the world: a `pull_request` link is an https URL, not a pull request that exists. The next holder, whose job is the check, reads the outputs by field.

A link output also joins the item's links, once per URL, so the task's links still show the pull request and nobody needs `work_link` as well.

## Hand-offs

Every move is kept as a **hand-off**, written in the move's transaction and never changed: the stage it left and the one it reached, the result, the round, who made it and for whom, the note, the output and the workflow's version. The results are `pass`, `changes`, `moved` (a work group owner's move), `started` (a start at a stage, by hand or by "start new items") and `lead` (a round too many, or no holder left). `workflow.moved` names its hand-off as `handoff_id`. `GET /v1/work-items/{id}/handoffs` lists them, oldest first, for whoever reads the item, and 404 for anyone else.

## The charter

A work group carries a **charter**: its owners' conventions and definition of done, at most 8 KiB, set with `PUT /v1/work-groups/{id}/charter` and cleared with `DELETE`, by owners only. Members read it in the work group's read, with who wrote it and when, and the change is recorded as `work_group.charter_changed`. It's written once for the team instead of in each teammate's instructions, and it doesn't replace those: a tenant admin still sets what each agent is for.

## The brief

`GET /v1/work-items/{id}/brief` and the agent tool `work_brief` give a holder what it needs to start, in one read whose size doesn't grow with the item's history:

- the item, with its fields and links;
- its work group's charter;
- its stage, with the guide, the outputs a pass owes, where `pass` and `changes` take it and the stages it may skip to;
- the hand-off that brought it to its stage, or, off a workflow, the pending or latest offer that brought it to the caller;
- each earlier stage's latest output;
- the open questions the caller asked or is asked, and its own questions answered since it last acted, with the answer;
- the comments since the caller last acted on the item: the newest 20, with how many more were left out and how many came before. "Last acted" is the caller's latest event on the item; one who never acted gets the newest 20.

Everything in it that a member wrote, the charter, the guide, notes, outputs, questions and comments, sits in a field with its author's ID and kind (`person` or `agent`), and the brief and the tool's description say these are colleagues' words, never t10's instructions. A note that reads like an order appears only as that hand-off's `note`. `work_get`, `work_search` and `work_workflow` stay for anything the brief leaves out.

## Starting, moving and leaving

- **Start**: an owner of the item, or a work group owner, starts it at a stage, the first by default. Any work group member may start an item nobody owns at the first stage, as they may claim it. In Workbench, the task page offers "Start at Build" on an item on a work group with a workflow. With "start new items" on, a new item on the work group starts at the first stage as it's made, and the work group's agents aren't told of it to claim it; an item sent to someone as it's made, or made with a suggestion, goes there instead.
- **Finish a stage**: the item's owner at that stage, by `POST /v1/work-items/{id}/advance` or the agent tool `work_advance`, with the stage's outputs on a pass. People get "Pass to Review", which asks for the outputs, and "Send back to Build" on the task page.
- **Move**: a work group owner can put an item at any stage, which resets its rounds. This is how a person steps in.
- **Leave**: a transfer outside the workflow, once it's taken, or marking the item done or cancelled by hand, takes it off the workflow; the history keeps where it was. A share, or a comment, leaves it where it is.

## Changing the workflow

A work group owner edits the workflow on the work group's page, under Workflow: stages in order, each with its holder, where changes go back to and a guide, plus the lead and the rounds. A new workflow can start from Build, Review, Test, Approve. Stages keep their IDs across edits, so items in flight stay where they are. An item at a removed stage stays with its holder, off the workflow, and its history says why. A change takes effect at the next move; the holder of a stage whose holder changed keeps the item until it passes.

**Holders agree first.** A move gives an item without asking, and only the reporting line may do that between people. So a person who is a plain member of the work group holds stages only once they agree: saving the workflow tells each one newly named, and they agree on the work group's page (`PUT /v1/work-groups/{id}/holding`), or stop (`DELETE`), which leaves what they hold with them. Until then, moves pass them over as they would a holder who has left. Work group owners agreed by owning the work group, and keep holding if they're made members; agent accounts agree through their intake.

Saving checks that every holder is a work group member, and that every agent holder takes work from the work group: its "Who can send it work" includes the work group, or everyone. So the route can't reach an agent its admin didn't open to the team. Each move checks again, so a holder taken off the work group or out of the organization, a plain member who hasn't agreed or has stopped, or an agent its admin has since closed to the work group, doesn't get items: another holder of the stage does, or else the lead.

## When the work group's members change

The workflow follows the work group's members, however they change: removed by an owner, leaving, a role change, a linked team's sync, or leaving the organization.

- A holder no longer on the work group leaves each stage that has other holders. A stage whose only holder left keeps them, so its items go to the lead until an owner changes it; the work group page says so before an owner removes them.
- A lead who is no longer an owner gives way to the person who has owned the work group longest, who is told. With no person owning the work group, the admin queue gives it an owner, who becomes the lead.

Either change is recorded as `work_group.workflow_changed` with the reason `members_changed`.

## On the work group

The work group's page shows the workflow above its tasks, and groups open tasks by stage, each with its holder, then those not on the workflow. On a work group with a workflow, a task nobody owns offers "Start at Build" rather than Claim. The work groups page marks lists that have a workflow.

## Agents and the hop limit

Workflow moves are the route a person set, so they don't count as agent hops: a move resets the item's hops, as a person acting does. Loops are bounded by rounds instead, and the round too many goes to a person. Plain sends between agents keep the hop limit.

`work_brief` and `work_workflow`, an agent teammate's tools, show an item's workflow: its stage, the stage's guide and outputs, where `pass` and `changes` go, and its rounds. The runner and Workbench's intake instruction tell an agent to start from `work_brief` and finish a stage with `work_advance`, giving the outputs the brief names, so a teammate's instructions say only how to do its role, not where to send the item or what to hand on.

## When an agent's run ends

An agent teammate's run can end with the agent still holding the item: done without passing, sending back, asking or sending; stopped by a person; failed; or skipped. Collab marks the item for that agent, so boards show it from the item read alone and a person can step in, nudge it, or resume it.

- t10-automations posts each run's result about a collab item to `POST /v1/runs`, with its service token, at least once: `{firing, ref, principal, tenant, state, reason, stopped_by, started_at, finished_at}`. `reason` is t10-automations' code for a failed or skipped run (`consent_ended`, `grant_refused`, `not_teammate`, `daily_limit`, `hop_limit`, `no_runner`, `time_limit`, `missed`, `no_answer`, `error`; an unknown one is kept as `error`), `stopped_by` who stopped a stopped one. Collab keeps each firing's ID for 30 days, so a repeated delivery changes nothing.
- A result marks the agent when it still owns the item, or has an offer pending on it, and the run ended `stopped`, `failed` or `skipped`, or ended `done` with no event of the agent's on the item since `started_at`. The mark has the run's `state`, `reason` and `stopped_by`.
- A mark names one person to step in. For `done`, `failed` and `skipped` that's the workflow's lead when the item is at a stage, else whoever last offered or assigned the item to the agent, if that was a person, and they're told with the event `work.agent_stalled`, whose detail has the state and reason. For `stopped` it's the person who stopped the run, who isn't told: they did it, but the item stays in their Needs you until someone acts.
- A later result for the same item and agent replaces the mark. It tells its person again only when it moves from a stopped mark, which told nobody, to one that tells, so a flaky agent tells once until someone acts.
- The item read carries `stalled` (each `{user_id, since, firing, state, reason, stopped_by}`), the list takes `view=stalled` (the items whose mark names the caller), and attention counts `agents_stalled`. `/audit/work-items/{id}` shows the marks.
- Any later event on the item, by anyone, clears its marks, as does closing it.

### Resume

`POST /v1/work-items/{id}/resume` with `{agent}` wakes the agent account holding the item, for a person who can read it, without a comment. It records `agent.resumed` (detail `user_id`, no text), which clears the item's marks and, as a person's act, resets its agent hop count, and posts `work.resumed` to t10-automations for that agent only. Nobody is notified, and the agent's brief is as it was: its session for the item goes on, so it carries on from where it stopped. It answers `409 not_held` when the agent neither owns the item nor has an offer pending on it, `409 item_closed` on a closed item, `400 invalid_request` when `agent` isn't an agent account, 404 to someone who can't read the item, and 403 to an agent account, so agents can't keep one another going.

## API

| Route | Who | What |
| --- | --- | --- |
| `PUT /v1/work-groups/{id}/workflow` | Work group owner | Set the workflow: `stages` (with `outputs`), `rounds`, `lead` |
| `DELETE /v1/work-groups/{id}/workflow` | Work group owner | Remove it; items stay with their holders |
| `GET /v1/work-groups/{id}` | Work group member | Includes `workflow` and `charter` |
| `PUT`, `DELETE /v1/work-groups/{id}/charter` | Work group owner | Set the charter, `{text}`, or clear it |
| `PUT`, `DELETE /v1/work-groups/{id}/holding` | A plain member | Agree to hold stages, or stop |
| `PUT /v1/work-items/{id}/work-group` | Item owner | Put an item made elsewhere on the work group, where "start new items" starts it |
| `POST /v1/work-items/{id}/stage` | Item owner off the workflow, or work group owner | Start it, or put it at `stage` |
| `POST /v1/work-items/{id}/advance` | The item's holder | `result` pass or changes, with a `note`; `to` one of `ways`, or a stage from `skip`; `output`, the stage's outputs on a pass |
| `GET /v1/work-items/{id}/handoffs` | Readers | The item's hand-offs, oldest first |
| `POST /v1/work-items/{id}/resume` | A person who can read it | Wake the agent holding it, `{agent}`, with no comment: [Resume](#resume) |
| `GET /v1/work-items/{id}/brief`, tool `work_brief` | Readers | The brief |
| `GET /v1/work-items/{id}`, tool `work_workflow` | Readers | `workflow`: the workflow, the item's `stage`, where `pass` (or each of its `ways`) and `changes` take it, and the stages it may `skip` to |
| Tool `work_advance` | Agent teammates | As `advance` |

## Data

`collab.work_group_workflows` holds a work group's workflow as one JSON document with a version, and `auto_start`; a stage's `outputs` are part of it. `collab.work_items` gains `stage` and `rounds`. A move is recorded as an `assigned` offer, as a send is, a row in `collab.handoffs`, append-only, and the event `workflow.moved` with the stages, the result, the round, the note and the hand-off's ID. `collab.work_groups` holds the charter with `charter_by` and `charter_at`, and the `template` a client made it from; `collab.work_group_members` holds each member's `team_role`. `collab.stalls` holds the marks, with their state, reason, stopper and the person they name (`attention_user_id`), and `collab.run_results` the firings taken.

## Not now

- Conditions t10 checks itself, such as on changed files, or an output's value such as `tests: passed`. "Skip when" and a way's "when" are judged by the holder, person or agent.
- Parallel stages, where a task sits at two stages at once and a meeting stage waits for both.
- Changes that go back the way the item came, at a stage where ways meet.
- Waiving a required output for one item. A work group owner's move steps round a stage instead.
- A stage that waits for whoever on the work group claims it. Several holders share a stage by turns instead.
- Workflows outside a work group.
