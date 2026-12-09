---
title: "Questions on work items"
audience: consumer
kind: design
status: current
summary: "How an item's owner asks a member about it without handing it on: asking, answering, who is waited on, the limits that stop agents questioning without end, and what happens to a question nobody answers."
---

# Questions on work items

Status: built, December 2026 (workspace change `add-team-handoffs`). Beside [workflows.md](workflows.md), whose hand-offs pass an item on; a question keeps it where it is.

## Why

Before questions, asking a colleague something about an item was a mention in a comment. Nothing recorded who was waiting on whom, nothing happened when nobody answered, and each exchange between agents used up the item's agent hops. A mention still tells someone something; a question is how a holder needs something from them.

## Asking

`POST /v1/work-items/{id}/questions`, `{to, question}`, or the agent tool `work_ask`:

- **Who asks.** Only an owner of the item: its holder. Anyone else gets 403. So the one asked can only answer, unless they own the item too, and two agents can't question each other without end.
- **Who is asked.** One active member who can already read the item, and not the asker: anyone else is `400 invalid_request`. A question grants nothing; collab doesn't add them to the item.
- **Asking an agent.** The agent account must take work from the asker, by the intake check a send makes: its reporting line, or its "Who can send it work". Otherwise `403 not_accepting`, so a question can't wake an agent its admin didn't open to the asker.
- **The item stays.** Its owners, stage and status don't change. A question is at most 2,000 characters.

`work_ask` and `work_answer` are agent teammates' own tools: an assistant acting for a person is refused, as with the other agent-only tools, and drafts a comment instead.

## Answering

`POST /v1/questions/{id}/answer`, `{answer}`, or `work_answer`, by the one asked now, once, with at most 4,000 characters. Anyone else gets 403; a question no longer open answers `409 not_open`. The asker may withdraw an open question with `DELETE /v1/questions/{id}`.

A question's states: `open`, `answered`, `withdrawn`, and `closed`, when it ends with the asker's hold.

## Who is waited on

- An item's read carries `questions`: its open questions, each with who asked, who is asked and since when, for whoever reads the item.
- `GET /v1/work-items/{id}/questions` lists all its questions with their answers. Workbench reads it so that a question stays in the task's Activity once it's answered, withdrawn or closed.
- `GET /v1/work-items?view=asked` is the items with a question open to the caller. Workbench puts them on Home's attention list.
- The brief holds the open questions the caller asked or is asked, and its own questions answered since it last acted, with the answer: that's where an agent woken by `work.answered` reads it.

## Telling and waking

- A person asked gets the notification `question.asked`, and a person who asked gets `question.answered`, both targeting the item.
- An agent account asked gets the event `work.asked`, and an agent account that asked gets `work.answered`, from the outbox with the grant and chain of the run that caused it, as collab's other events carry. Both are in the manifest's `trigger_events`. Only the one the event is for is woken, whether or not it holds the item.
- An agent teammate's intake automation keeps one conversation per item, so the answer reaches the asker in the conversation it asked from.

## Limits

- One open question per asker per item: another answers `409 question_open`.
- At most 5 questions per asker on an item between two moves of it, along its workflow or by a send that's taken: one more answers `429 question_limit`, with a message to send the item to the workflow's lead or the asker's manager instead.
- Questions and answers don't count as agent hops, and a person answering doesn't reset them: they don't pass the item on.
- Each question to an agent costs a run, which the intake check, these limits and the teammate's own `runs_per_day` bound.

## A question ends with the asker's hold

An open question closes, as `closed`, in the transaction that ends its asker's hold: when they stop owning the item, by a move along the workflow, a send that's taken or giving it up, or when the item is done, cancelled or deleted. A closed question refuses an answer with `409 not_open`, and the one asked no longer sees it waiting.

## A question nobody answers goes to a person

The sweep, every 15 minutes, re-addresses once a question open past the tenant's wait: 24 hours, or 1 hour when an agent is asked. Tenant admins change both in collab's settings (`question_wait_minutes`, `agent_question_wait_minutes`, 5 minutes to 14 days). It goes:

1. to the workflow's lead, when the item is at a stage, unless the lead is the asker or already the one asked;
2. or else to the asker's nearest active manager.

With nobody to go to, it stays open. The one asked first is told it went on, and isn't woken by it again; the new recipient is asked, notified with how long it waited. The question keeps both: `first_to` and `to`, with `readdressed_at`, and the event `question.readdressed`.

**When the one asked leaves.** A question whose recipient leaves the organization, is suspended or can no longer read the item is re-addressed the same way without waiting: at once when a work group owner takes them off the work group and the item is on a workflow, and otherwise at the next sweep.

## API and tools

| Route or tool | Who | What |
| --- | --- | --- |
| `POST /v1/work-items/{id}/questions`, tool `work_ask` | An owner of the item | Ask `to` a `question` |
| `GET /v1/work-items/{id}/questions` | Readers | All its questions |
| `POST /v1/questions/{id}/answer`, tool `work_answer` | The one asked | Answer |
| `DELETE /v1/questions/{id}` | The asker | Withdraw |
| `GET /v1/work-items?view=asked` | Anyone | Items waiting on the caller's answer |

Error codes: `question_open`, `question_limit`, `not_open`, `not_accepting`, `invalid_request`, `forbidden`.

## Data

`collab.questions` holds each question with its asker, who is asked now and who was asked first, the question and answer, its state and stage, and when it was asked, answered, re-addressed and ended. A partial unique index keeps one open question per asker per item. Triggers on `collab.work_item_owners` and `collab.work_items` close an asker's open questions in the transaction that ends their hold. `collab.tenant_settings` holds the two waits.

## Not now

- Questions and hand-offs as ontology objects for assistants, and the Flutter app's screens for them.
- Questions that aren't about an item.
