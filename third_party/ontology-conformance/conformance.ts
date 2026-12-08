/**
 * Black-box tests of the ontology contract (README.md). It speaks only HTTP and MCP to a module, so a module in any
 * language can run it, with three test tokens and a config naming the module's own fixtures:
 *
 *   node contracts/ontology/conformance.ts <module URL> <config.json>
 *   node contracts/ontology/conformance.ts --self-test   # against t10-modkit's stub, unbroken and broken each way
 *
 * The config, such as testdata/stub.json, gives:
 *   tokens: in_scope (a person who sees `visible`), out_of_scope (a person in the same tenant who doesn't), agent (a
 *     delegated token for in_scope's person whose grant holds <prefix>:read and <prefix>:propose), and optionally
 *     agent_read_only (one whose grant holds only <prefix>:read), without which the grant check is skipped, and
 *     agent_apply (one for in_scope's person whose grant also holds <prefix>:act and <prefix>:apply, as when the person
 *     let their assistant act without asking), without which the auto-apply checks are skipped;
 *   visible: a reference in_scope sees;
 *   search: {type, body, limit, expect}: a search in_scope sees `expect` objects of, paged by `limit`;
 *   forbidden, wrong_state, apply: {action, object, params}: an action in_scope sees but may not take, one on an
 *     object in a state that refuses it, and a repeatable one;
 *   idempotent: an idempotent action; undo: an undo action, with `dependent`, an action that then depends on it. A
 *     module with none leaves them out, and those checks are skipped. A module where nothing can depend on an undo
 *     action leaves out `dependent`, and the undo_conflict check is skipped;
 *   auto_apply: optionally, an action with tier propose that in_scope may take, for agent_apply to apply through
 *     <prefix>_act. A module whose manifest doesn't list auto_apply skips those checks;
 *   sensitive: optionally, a reference in_scope sees with a value in a sensitive property, for the masking checks.
 *     Without it the suite looks for one with in_scope's search of each type that has a sensitive property;
 *   mcp: optionally, the path of the module's MCP endpoint, /mcp when left out;
 *   partial: optionally, {token, type}: a person's token in a tenant whose configuration breaks a rule, and a type to
 *     search there, for the check that a broken layer is served partially.
 * agent_apply's grant also holds <prefix>:act, which <prefix>_withdraw needs to undo what an agent applied.
 * An object may be "$first:<type>", the first object in_scope's search finds, or "$newest:<type>", the same, read
 * when it's used. The self-test needs Go and the t10-modkit checkout beside this workspace.
 */
import { type ChildProcess, execFileSync, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { checkDescriptor } from "./descriptor.ts";

type Json = any;
type ActionCase = { action: string; object?: string; params: Record<string, Json> };
export type Config = {
	tokens: { in_scope: string; out_of_scope: string; agent: string; agent_read_only?: string; agent_apply?: string };
	visible: string;
	search: { type: string; body: Record<string, Json>; limit: number; expect: number };
	forbidden: ActionCase;
	wrong_state: ActionCase;
	apply: ActionCase;
	idempotent?: ActionCase;
	undo?: ActionCase & { dependent?: ActionCase };
	auto_apply?: ActionCase;
	sensitive?: string;
	mcp?: string;
	partial?: { token: string; type: string };
};

class Failure extends Error {}
const must = (ok: unknown, message: string) => {
	if (!ok) throw new Failure(message);
};

type Answer = { status: number; body: Json; text: string };

/** Runs every check, and answers the names of those that failed, each with why. */
export async function runSuite(base: string, config: Config, log: (line: string) => void = () => {}): Promise<string[]> {
	const call = async (method: string, path: string, token?: string, body?: unknown, headers: Record<string, string> = {}): Promise<Answer> => {
		const h: Record<string, string> = { ...headers };
		if (token) h.authorization = `Bearer ${token}`;
		if (body !== undefined) h["content-type"] = "application/json";
		const res = await fetch(base + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
		const text = await res.text();
		let parsed: Json;
		try {
			parsed = JSON.parse(text);
		} catch {
			parsed = undefined;
		}
		return { status: res.status, body: parsed, text };
	};
	const { in_scope: person, out_of_scope: outsider, agent } = config.tokens;
	const split = (ref: string) => {
		const [module, type, ...rest] = ref.split(":");
		return { module, type, id: rest.join(":") };
	};
	const objectPath = (ref: string) => `/v1/objects/${encodeURIComponent(split(ref).type)}/${encodeURIComponent(split(ref).id)}`;
	const resolveRef = async (ref: string | undefined): Promise<string | undefined> => {
		const m = ref?.match(/^\$(first|newest):(\w+)$/);
		if (!m) return ref;
		const found = await call("POST", `/v1/objects/${m[2]}/search`, person, { limit: 1 });
		must(found.status === 200 && found.body.objects.length > 0, `${ref}: in_scope's search of ${m[2]} found nothing`);
		return found.body.objects[0].ref;
	};
	const body = async (c: ActionCase, revision?: number) => {
		const object = await resolveRef(c.object);
		const params: Record<string, Json> = {};
		for (const [k, v] of Object.entries(c.params)) params[k] = typeof v === "string" && v.startsWith("$") ? await resolveRef(v) : v;
		let rev = revision;
		if (rev === undefined && object) {
			const got = await call("GET", objectPath(object), person);
			must(got.status === 200, `${object} isn't visible to in_scope (${got.status})`);
			rev = got.body.revision;
		}
		return { object, revision: rev, params };
	};
	const apply = async (c: ActionCase, token = person, key?: string, revision?: number) =>
		call("POST", `/v1/actions/${encodeURIComponent(c.action)}/apply`, token, await body(c, revision), key ? { "idempotency-key": key } : {});

	let manifest: Json;
	let descriptor: Json;
	const failed: string[] = [];
	const check = async (name: string, run: () => Promise<void>, skip?: string) => {
		if (skip) {
			log(`skip ${name}: ${skip}`);
			return;
		}
		try {
			await run();
			log(`ok   ${name}`);
		} catch (e) {
			const why = e instanceof Error ? e.message : String(e);
			failed.push(`${name}: ${why}`);
			log(`FAIL ${name}: ${why}`);
		}
	};

	await check("manifest lists ontology", async () => {
		const m = await call("GET", "/v1/module", person);
		must(m.status === 200, `GET /v1/module answered ${m.status}`);
		manifest = m.body;
		must((manifest.features ?? []).includes("ontology"), "features doesn't list ontology");
	});
	await check("the config's fixtures fit", async () => {
		// Each fixture's object, as in_scope reads it, must list its action the way the checks that use it need, or
		// those checks fail for the config rather than the module. The rules are the template's module.md.
		const wants: [string, ActionCase, string][] = [
			["forbidden", config.forbidden, "forbidden"],
			["wrong_state", config.wrong_state, "wrong_state"],
			["apply", config.apply, ""],
		];
		const problems: string[] = [];
		for (const [name, c, reason] of wants) {
			if (!c.object) continue; // a create has no object to list it
			let ref: string | undefined;
			try {
				ref = await resolveRef(c.object);
			} catch (e) {
				problems.push(`${name}: ${e instanceof Error ? e.message : e}`);
				continue;
			}
			const got = await call("GET", objectPath(ref!), person);
			if (got.status !== 200) {
				problems.push(`${name}: ${ref} isn't visible to in_scope (${got.status}); name a record in_scope sees`);
				continue;
			}
			const entry = (got.body.actions ?? []).find((a: Json) => a.action === c.action);
			const first = c.object.startsWith("$") ? ` (${c.object} resolved to it: the first record in the type's default sort that in_scope sees)` : "";
			if (!entry) {
				problems.push(`${name}: ${ref}${first} doesn't list ${c.action} among its actions; name an action on its type`);
			} else if (reason === "" && !entry.allowed) {
				problems.push(`${name}: ${c.action} isn't allowed on ${ref}${first}, reason ${entry.reason}; ${c.object.startsWith("$") ? `${c.object.split(":")[0]}:<type>` : "the object"} must be a record the action is allowed on`);
			} else if (reason === "forbidden" && entry.allowed) {
				problems.push(`${name}: ${c.action} is allowed on ${ref}${first} for in_scope; it must be refused by the module's own rule, which an administrator doesn't pass (in_scope is a tenant administrator when the module runs alone), such as only a record's author may`);
			} else if (reason === "wrong_state" && entry.allowed) {
				problems.push(`${name}: ${c.action} is allowed on ${ref}${first}; name a record whose state refuses it`);
			} else if (reason !== "" && entry.reason !== reason) {
				problems.push(`${name}: ${c.action} on ${ref}${first} is refused with ${entry.reason}, not ${reason}`);
			}
		}
		must(problems.length === 0, problems.join("; "));
	});
	await check("descriptor answers people and agents, not anonymous callers", async () => {
		const d = await call("GET", "/v1/ontology", person);
		must(d.status === 200, `a person's token answered ${d.status}`);
		descriptor = d.body;
		must(descriptor.module === manifest?.id, `module ${descriptor.module} isn't the manifest's id ${manifest?.id}`);
		must((await call("GET", "/v1/ontology", agent)).status === 200, "a delegated token can't read the descriptor");
		const none = await call("GET", "/v1/ontology");
		must(none.status === 401 && typeof none.body?.error === "string", `no token answered ${none.status} ${none.text}`);
	});
	await check("descriptor meets the schema and the contract's rules", async () => {
		const errors = checkDescriptor(descriptor);
		must(errors.length === 0, errors.join("; "));
	});
	await check("a module with an undoable action names it in the config", async () => {
		const undoable = Object.entries(descriptor?.action_types ?? {}).filter(([, a]: [string, Json]) => a.agent === "undoable").map(([k]) => k);
		must(undoable.length === 0 || config.undo !== undefined, `the descriptor has ${undoable.join(", ")}, so the config needs undo`);
	});
	await check("descriptor's events are in the manifest", async () => {
		const named = new Set<string>();
		for (const field of ["events", "trigger_events"]) {
			const v = manifest?.[field];
			for (const k of Array.isArray(v) ? v : Object.keys(v ?? {})) named.add(k);
		}
		for (const kind of Object.keys(descriptor?.events ?? {})) must(named.has(kind), `the manifest doesn't name ${kind}`);
	});
	await check("objects have the contract's shape and actions lists", async () => {
		const o = await call("GET", objectPath(config.visible), person);
		must(o.status === 200, `GET ${config.visible} answered ${o.status}`);
		for (const k of ["ref", "type", "title", "revision", "properties", "actions"]) must(k in o.body, `the answer has no ${k}`);
		must(o.body.ref === config.visible, `ref ${o.body.ref}`);
		const type = split(config.visible).type;
		const declared = Object.entries(descriptor.action_types).filter(([, a]: [string, Json]) => a.on === type).map(([k]) => k).sort();
		const listed = o.body.actions.map((a: Json) => a.action).sort();
		must(JSON.stringify(declared) === JSON.stringify(listed), `actions lists ${listed}, the descriptor declares ${declared}`);
		for (const a of o.body.actions) must(typeof a.allowed === "boolean" && (a.allowed || typeof a.reason === "string"), `${a.action} has no reason`);
	});
	await check("objects a caller can't reach answer 404, as missing ones do", async () => {
		const hidden = await call("GET", objectPath(config.visible), outsider);
		const missing = await call("GET", `/v1/objects/${split(config.visible).type}/conformance-missing-${randomUUID()}`, outsider);
		must(hidden.status === 404, `out_of_scope got ${hidden.status}`);
		must(hidden.text === missing.text, `hidden ${hidden.text} and missing ${missing.text} differ`);
	});
	await check("unknown types answer 404 unknown_type", async () => {
		const a = await call("GET", "/v1/objects/conformance_nothing/x", person);
		must(a.status === 404 && a.body?.error === "unknown_type", `answered ${a.status} ${a.text}`);
	});
	await check("delegated tokens are refused on object routes", async () => {
		for (const [method, path, b] of [
			["GET", objectPath(config.visible)],
			["POST", `/v1/objects/${split(config.visible).type}/search`, {}],
			["POST", "/v1/objects/resolve", { refs: [config.visible] }],
		] as const) {
			const a = await call(method, path, agent, b);
			must(a.status === 401, `${method} ${path} answered ${a.status}`);
		}
	});
	await check("search applies scope before sorting and paging", async () => {
		const { type, body: q, limit, expect } = config.search;
		let cursor: string | undefined;
		const seen: string[] = [];
		let first = true;
		for (let pages = 0; pages < 50; pages++) {
			const a = await call("POST", `/v1/objects/${type}/search`, person, { ...q, limit, ...(cursor ? { cursor } : {}) });
			must(a.status === 200, `search answered ${a.status} ${a.text}`);
			const objs = a.body.objects as Json[];
			if (first) must(objs.length === Math.min(limit, expect), `the first page has ${objs.length} objects, not ${Math.min(limit, expect)}`);
			first = false;
			for (const o of objs) {
				must((await call("GET", objectPath(o.ref), person)).status === 200, `search answered ${o.ref}, which get doesn't`);
				seen.push(o.ref);
			}
			cursor = a.body.next_cursor;
			if (!cursor) break;
		}
		must(seen.length === expect && new Set(seen).size === expect, `found ${seen.length} (${new Set(seen).size} distinct), not ${expect}`);
	});
	await check("search refuses bad bodies", async () => {
		const type = config.search.type;
		for (const [what, b] of [
			["a limit over 100", { limit: 101 }],
			["an unknown property", { filter: { property: "conformance_nothing", op: "eq", value: 1 } }],
			["a cursor it didn't issue", { cursor: "Y29uZm9ybWFuY2U" }],
		] as const) {
			const a = await call("POST", `/v1/objects/${type}/search`, person, b);
			must(a.status === 400 && typeof a.body?.error === "string", `${what} answered ${a.status}`);
		}
	});
	await check("resolve leaves out what it can't show", async () => {
		const refs = [config.visible, `${split(config.visible).module}:${split(config.visible).type}:conformance-missing`, "conformance:thing:x"];
		const mine = await call("POST", "/v1/objects/resolve", person, { refs });
		must(mine.status === 200, `answered ${mine.status}`);
		const got = mine.body.objects.map((o: Json) => o.ref);
		must(JSON.stringify(got) === JSON.stringify([config.visible]), `in_scope resolved ${got}`);
		const theirs = await call("POST", "/v1/objects/resolve", outsider, { refs });
		const leaked = theirs.body?.objects?.map((o: Json) => o.ref) ?? [];
		must(theirs.status === 200 && leaked.length === 0, `out_of_scope resolved ${leaked}`);
	});
	await check("delegated tokens are refused on action, proposal and undo routes", async () => {
		for (const [method, path] of [
			["POST", `/v1/actions/${config.apply.action}/validate`],
			["POST", `/v1/actions/${config.apply.action}/apply`],
			["POST", "/v1/undo/conformance"],
			["GET", "/v1/proposals"],
			["POST", "/v1/proposals/conformance/confirm"],
			["POST", "/v1/proposals/conformance/dismiss"],
		] as const) {
			const a = await call(method, path, agent, method === "POST" ? {} : undefined);
			must(a.status === 401, `${method} ${path} answered ${a.status}`);
		}
	});
	await check("apply answers 403 to a visible object it refuses, and 404 to a hidden one", async () => {
		const a = await apply(config.forbidden);
		must(a.status === 403, `answered ${a.status} ${a.text}`);
		const b = await apply(config.apply, outsider);
		must(b.status === 404, `out_of_scope's apply answered ${b.status}`);
	});
	await check("apply answers 409 wrong_state", async () => {
		const a = await apply(config.wrong_state);
		must(a.status === 409 && a.body?.error === "wrong_state", `answered ${a.status} ${a.text}`);
	});
	await check("apply answers 409 stale_revision", async () => {
		const b = await body(config.apply);
		const first = await call("POST", `/v1/actions/${config.apply.action}/apply`, person, b);
		must(first.status === 200, `the first apply answered ${first.status} ${first.text}`);
		const again = await call("POST", `/v1/actions/${config.apply.action}/apply`, person, b);
		must(again.status === 409 && again.body?.error === "stale_revision", `the stale apply answered ${again.status} ${again.text}`);
	});
	await check("idempotent actions replay the first answer, and refuse a new body under the same key", async () => {
		const idempotent = config.idempotent!;
		const key = `conformance-${randomUUID()}`;
		const b = await body(idempotent);
		const path = `/v1/actions/${idempotent.action}/apply`;
		const none = await call("POST", path, person, b);
		must(none.status === 400, `no key answered ${none.status}`);
		const one = await call("POST", path, person, b, { "idempotency-key": key });
		const two = await call("POST", path, person, b, { "idempotency-key": key });
		must(one.status === 200 && two.status === 200, `answered ${one.status} and ${two.status}`);
		must(JSON.stringify(one.body) === JSON.stringify(two.body), `the replay answered ${two.text}, not ${one.text}`);
		const other = await call("POST", path, person, { ...b, revision: (b.revision ?? 0) + 1000 }, { "idempotency-key": key });
		must(other.status === 409, `another body under the same key answered ${other.status}`);
	}, config.idempotent ? undefined : "the config names no idempotent action");
	await check("undo works by ID within its window, once, and only for its person, and lists it until then", async () => {
		const a = await apply(config.undo!, person, `conformance-${randomUUID()}`);
		must(a.status === 200 && typeof a.body?.undo?.id === "string", `apply answered ${a.status} ${a.text}`);
		must(Date.parse(a.body.undo.expires_at) > Date.now(), "expires_at is past");
		const id = a.body.undo.id;
		const listed = async (token: string) => {
			const l = await call("GET", "/v1/undo", token);
			must(l.status === 200 && Array.isArray(l.body?.undo), `GET /v1/undo answered ${l.status} ${l.text}`);
			return (l.body.undo as Json[]).some((u) => u.id === id);
		};
		must(await listed(person), "GET /v1/undo doesn't list what the person can undo");
		must(!(await listed(outsider)), "GET /v1/undo lists another person's undo");
		must((await call("POST", `/v1/undo/${id}`, outsider, {})).status === 404, "another person could undo it");
		must((await call("POST", `/v1/undo/${id}`, agent, {})).status === 401, "a delegated token could undo it");
		const done = await call("POST", `/v1/undo/${id}`, person, {});
		must(done.status === 200, `undo answered ${done.status} ${done.text}`);
		const again = await call("POST", `/v1/undo/${id}`, person, {});
		must(again.status === 409, `a second undo answered ${again.status}`);
		must(!(await listed(person)), "GET /v1/undo still lists an undone action");
	}, config.undo ? undefined : "the config names no undoable action");
	await check("undo after a dependent change answers 409 undo_conflict", async () => {
		const a = await apply(config.undo!, person, `conformance-${randomUUID()}`);
		must(a.status === 200, `apply answered ${a.status} ${a.text}`);
		const dep = await apply(config.undo!.dependent!);
		must(dep.status === 200, `the dependent change answered ${dep.status} ${dep.text}`);
		const u = await call("POST", `/v1/undo/${a.body.undo.id}`, person, {});
		must(u.status === 409 && u.body?.error === "undo_conflict", `undo answered ${u.status} ${u.text}`);
	}, !config.undo ? "the config names no undoable action" : !config.undo.dependent ? "the config names no change that depends on an undoable one" : undefined);
	await check("proposals list the caller's own drafts", async () => {
		const a = await call("GET", "/v1/proposals", person);
		must(a.status === 200 && Array.isArray(a.body?.proposals), `answered ${a.status} ${a.text}`);
	});
	await check("search answers a total across pages", async () => {
		const { type, body: q, limit, expect } = config.search;
		const a = await call("POST", `/v1/objects/${type}/search`, person, { ...q, limit });
		must(a.status === 200, `search answered ${a.status} ${a.text}`);
		must(a.body.total === expect && a.body.total_capped === false, `total ${a.body.total}, total_capped ${a.body.total_capped}, not ${expect} and false`);
	});
	const textType = Object.entries(descriptor?.object_types ?? {}).find(([, t]: [string, Json]) => (t.text_search ?? []).length > 0)?.[0];
	const plainType = Object.entries(descriptor?.object_types ?? {}).find(([, t]: [string, Json]) => (t.text_search ?? []).length === 0)?.[0];
	await check(
		"search takes q over a type's text_search, and refuses it on a type without",
		async () => {
			if (textType) {
				const a = await call("POST", `/v1/objects/${textType}/search`, person, { q: `conformance-${randomUUID()}` });
				must(a.status === 200 && a.body.objects.length === 0 && a.body.total === 0, `q nothing matches answered ${a.status} ${a.text.slice(0, 200)}`);
			}
			if (plainType) {
				const b = await call("POST", `/v1/objects/${plainType}/search`, person, { q: "x" });
				must(b.status === 400 && b.body?.error === "filter_not_allowed", `q on ${plainType} answered ${b.status} ${b.text}`);
			}
		},
		textType || plainType ? undefined : "the descriptor declares no object type",
	);
	await check("objects name the module's own references they point at", async () => {
		const o = await call("GET", objectPath(config.visible), person);
		must(o.status === 200, `GET ${config.visible} answered ${o.status}`);
		const props = descriptor.object_types[split(config.visible).type]?.properties ?? {};
		for (const [name, value] of Object.entries(o.body.properties ?? {})) {
			if (props[name]?.type !== "ref" || typeof value !== "string" || split(value).module !== descriptor.module) continue;
			const target = await call("GET", objectPath(value), person);
			if (target.status !== 200) continue;
			must(o.body.titles?.[value] === target.body.title, `titles[${value}] is ${o.body.titles?.[value]}, not ${target.body.title}`);
		}
	});

	// Refusals say what would fit, and objects name what is open.
	// A type's transitions of a property, the core's then the tenant layer's.
	const transitionsOf = (type: string, prop: string, d: Json = descriptor): Json[] => [
		...(d?.object_types?.[type]?.transitions?.[prop] ?? []),
		...(d?.tenant?.object_types?.[type]?.transitions?.[prop] ?? []),
	];
	const paramsOf = (action: string): Record<string, Json> => {
		const out: Record<string, Json> = {};
		const on = descriptor?.action_types?.[action]?.on;
		for (const [name, p] of Object.entries(descriptor?.action_types?.[action]?.params ?? {}) as [string, Json][]) {
			const added: string[] = p.transition ? transitionsOf(on, p.transition).map((t) => t.id) : (descriptor?.tenant?.action_types?.[action]?.values?.[name] ?? []);
			out[name] = { ...p, values: [...new Set([...(p.values ?? []), ...added])] };
		}
		return out;
	};
	const objectsOf = async (type: string, limit = 20): Promise<Json[]> => {
		const found = await call("POST", `/v1/objects/${encodeURIComponent(type)}/search`, person, { limit });
		return found.status === 200 ? found.body.objects : [];
	};
	const validate = (action: string, object: string | undefined, params: Record<string, Json>, revision?: number) =>
		call("POST", `/v1/actions/${encodeURIComponent(action)}/validate`, person, { ...(object ? { object } : {}), ...(revision ? { revision } : {}), params });
	// The same JSON, whatever the order of its keys.
	const same = (a: Json, b: Json): boolean => {
		const sort = (v: Json): Json => (Array.isArray(v) ? v.map(sort) : v !== null && typeof v === "object" ? Object.fromEntries(Object.keys(v).sort().map((k) => [k, sort(v[k])])) : v);
		return JSON.stringify(sort(a)) === JSON.stringify(sort(b));
	};
	const errorOn = (answer: Answer, param: string): Json => (answer.body?.errors ?? []).find((e: Json) => e.param === param);
	// An action allowed on an object in_scope sees, with an enum parameter that has values.
	const enumCase = async (): Promise<{ action: string; object: string; param: string; values: string[] } | undefined> => {
		for (const [action, a] of Object.entries(descriptor?.action_types ?? {}) as [string, Json][]) {
			if (!a.on) continue;
			const param = Object.entries(paramsOf(action)).find(([, p]: [string, Json]) => p.type === "enum" && !p.transition && p.values.length > 0)?.[0];
			if (!param) continue;
			for (const o of await objectsOf(a.on)) {
				const entry = o.actions.find((s: Json) => s.action === action);
				if (entry?.allowed) return { action, object: o.ref, param, values: entry.open?.[param] ?? paramsOf(action)[param].values };
			}
		}
		return undefined;
	};
	// A module need not have an enum parameter; the checks of one skip without it.
	const firstEnumCase = await enumCase();
	await check("parameter errors say what would fit", async () => {
		const { action, object, param, values } = firstEnumCase!;
		const outside = await validate(action, object, { [param]: `conformance-${randomUUID()}`, conformance_unknown: 1 });
		must(outside.status === 200 && outside.body?.valid === false, `validate answered ${outside.status} ${outside.text}`);
		const notAllowed = errorOn(outside, param);
		must(notAllowed?.code === "not_allowed", `the value outside ${param}'s values answered ${JSON.stringify(notAllowed)}`);
		must(Array.isArray(notAllowed.allowed) && notAllowed.allowed.length > 0 && notAllowed.allowed.every((v: string) => values.includes(v)), `not_allowed on ${param} has allowed ${JSON.stringify(notAllowed.allowed)}, not among ${JSON.stringify(values)}`);
		must(notAllowed.allowed.length <= 50 && (notAllowed.allowed.length === 50 || !notAllowed.allowed_capped), "allowed is capped at 50");
		const unknown = errorOn(outside, "conformance_unknown");
		const declared = Object.keys(paramsOf(action)).sort();
		must(unknown?.code === "unknown" && JSON.stringify([...(unknown.allowed ?? [])].sort()) === JSON.stringify(declared), `an unknown parameter answered ${JSON.stringify(unknown)}, not unknown with ${declared}`);
		const typed = await validate(action, object, { [param]: 5 });
		const wrong = errorOn(typed, param);
		must(wrong?.code === "wrong_type" && typeof wrong.expected === "string" && wrong.expected.startsWith("enum"), `a number for ${param} answered ${JSON.stringify(wrong)}`);
	}, firstEnumCase ? undefined : "no object in_scope sees has an allowed action with an enum parameter that has values");
	await check("stale_revision names the current revision", async () => {
		const b = await body(config.apply);
		const v = await validate(config.apply.action, b.object, b.params, (b.revision ?? 0) + 1000);
		const stale = errorOn(v, "");
		must(stale?.code === "stale_revision" && stale.revision === b.revision, `validate with an old revision answered ${v.text}`);
		const a = await call("POST", `/v1/actions/${config.apply.action}/apply`, person, { ...b, revision: (b.revision ?? 0) + 1000 });
		must(a.status === 409 && a.body?.error === "stale_revision" && a.body.revision === b.revision, `apply with an old revision answered ${a.status} ${a.text}`);
	});
	// The first object in_scope sees whose actions list open values; a module need not have any.
	let openCase: { ref: string; action: string; param: string; open: string[] } | undefined;
	for (const type of Object.keys(descriptor?.object_types ?? {})) {
		for (const o of await objectsOf(type)) {
			const entry = o.actions.find((s: Json) => s.open && Object.keys(s.open).length > 0);
			if (!entry || openCase) continue;
			const [param, open] = Object.entries(entry.open)[0] as [string, string[]];
			openCase = { ref: o.ref, action: entry.action, param, open };
			must(entry.allowed === true && Array.isArray(open), `${o.ref}'s ${entry.action} lists open on a refused action`);
		}
	}
	await check(
		"open values validate, and others are refused with the open ones",
		async () => {
			const { ref, action, param, open } = openCase!;
			if (open.length > 0) {
				const fits = await validate(action, ref, { [param]: open[0] });
				must(!errorOn(fits, param), `${action} on ${ref} refuses ${param} ${open[0]}, which is open: ${fits.text}`);
			}
			const other = paramsOf(action)[param]?.values?.find((v: string) => !open.includes(v)) ?? `conformance-${randomUUID()}`;
			const refused = errorOn(await validate(action, ref, { [param]: other }), param);
			must(refused?.code === "not_allowed" && same(refused.allowed, open), `${action} on ${ref} answered ${JSON.stringify(refused)} for ${param} ${other}, not not_allowed with ${JSON.stringify(open)}`);
		},
		openCase ? undefined : "no object in_scope sees lists open values",
	);
	const declaresWhen = Object.entries(descriptor?.action_types ?? {}).filter(([, a]: [string, Json]) => a.when) as [string, Json][];
	await check("a declared when matches the object's entry and its needs", async () => {
		let refused = 0;
		for (const [action, a] of declaresWhen) {
			for (const o of await objectsOf(a.on)) {
				const entry = o.actions.find((s: Json) => s.action === action);
				const is = o.properties?.[a.when.property];
				if (typeof is !== "string" || entry?.reason === "forbidden") continue;
				const fits = a.when.in ? a.when.in.includes(is) : !a.when.not_in.includes(is);
				if (fits) {
					must(!entry.needs, `${o.ref}'s ${action} has needs, though ${a.when.property} ${is} fits its when`);
					continue;
				}
				const needs = { property: a.when.property, is, ...(a.when.in ? { in: a.when.in } : { not_in: a.when.not_in }) };
				must(!entry.allowed && entry.reason === "wrong_state" && same(entry.needs, needs), `${o.ref}'s ${action} is ${JSON.stringify(entry)}, not wrong_state with ${JSON.stringify(needs)}`);
				const v = errorOn(await validate(action, o.ref, {}), "");
				must(v?.code === "wrong_state" && same(v.needs, needs), `validating ${action} on ${o.ref} answered ${JSON.stringify(v)}`);
				refused++;
			}
		}
		must(refused > 0, "no object in_scope sees is refused by a declared when");
	}, declaresWhen.length > 0 ? undefined : "the descriptor declares no when");
	await check("unknown names list the known ones", async () => {
		const t = await call("GET", "/v1/objects/conformance_nothing/x", person);
		for (const type of Object.keys(descriptor.object_types).slice(0, 50)) must((t.body?.allowed ?? []).includes(type), `unknown_type's allowed leaves out ${type}: ${t.text}`);
		const a = await call("POST", "/v1/actions/conformance.nothing/validate", person, {});
		must(a.status === 404 && a.body?.error === "unknown_action", `an unknown action answered ${a.status} ${a.text}`);
		for (const action of Object.keys(descriptor.action_types).slice(0, 50)) must((a.body?.allowed ?? []).includes(action), `unknown_action's allowed leaves out ${action}`);
		const type = config.search.type;
		const p = await call("POST", `/v1/objects/${type}/search`, person, { filter: { property: "conformance_nothing", op: "eq", value: 1 } });
		const props = Object.keys({ ...(descriptor.object_types[type]?.properties ?? {}), ...(descriptor.tenant?.object_types?.[type]?.properties ?? {}) });
		for (const prop of props.slice(0, 50)) must((p.body?.allowed ?? []).includes(prop), `an unknown property's allowed leaves out ${type}.${prop}: ${p.text}`);
	});

	// The generated tools, over MCP, as an agent calls them.
	const mcpPath = config.mcp ?? "/mcp";
	const prefix: string = manifest?.action_prefix ?? descriptor?.module;
	let rpcID = 0;
	type ToolAnswer = { status: number; error?: string; data?: Json; text: string; structured?: Json; details?: Json };
	const listTools = async (token?: string): Promise<Json[]> => {
		const a = await call("POST", mcpPath, token, { jsonrpc: "2.0", id: ++rpcID, method: "tools/list" });
		must(a.status === 200 && Array.isArray(a.body?.result?.tools), `tools/list answered ${a.status} ${a.text.slice(0, 200)}`);
		return a.body.result.tools;
	};
	// A tool's answer: its data from inside <module_record>, or its error code (the HTTP one for a refused call).
	const tool = async (name: string, args: Json, token = agent): Promise<ToolAnswer> => {
		const a = await call("POST", mcpPath, token, { jsonrpc: "2.0", id: ++rpcID, method: "tools/call", params: { name, arguments: args } });
		if (a.status !== 200) return { status: a.status, error: a.body?.error ?? String(a.status), text: a.text };
		const result = a.body?.result;
		const text: string = result?.content?.[0]?.text ?? "";
		if (result?.isError) {
			// The first line is "code: message"; details follow inside <module_record>.
			const d = text.match(/^[^\n]*\n<module_record module="([a-z][a-z0-9_]*)">\n([\s\S]*)\n<\/module_record>$/);
			let details: Json;
			try {
				details = d ? JSON.parse(d[2]) : undefined;
			} catch {
				details = undefined;
			}
			return { status: 200, error: text.split(/[:\s]/)[0], text, details };
		}
		const structured = result?.structuredContent;
		const m = text.match(/^<module_record module="([a-z][a-z0-9_]*)">\n([\s\S]*)\n<\/module_record>$/);
		if (!m) return { status: 200, text, structured };
		let data: Json;
		try {
			data = JSON.parse(m[2]);
		} catch {
			return { status: 200, text, structured };
		}
		return { status: 200, data, text, structured };
	};
	const toolData = async (name: string, args: Json, token = agent): Promise<Json> => {
		const a = await tool(name, args, token);
		must(a.data !== undefined, `${name} answered ${a.error ? `error ${a.error}` : `no data: ${a.text.slice(0, 200)}`}`);
		return a.data;
	};
	const sensitiveOf = (type: string): string[] => {
		const props = { ...(descriptor?.object_types?.[type]?.properties ?? {}), ...(descriptor?.tenant?.object_types?.[type]?.properties ?? {}) };
		return Object.entries(props).filter(([, p]: [string, Json]) => p?.sensitivity).map(([k]) => k);
	};
	// A type's properties with its tenant layer's, values merged, as the agent's describe answers them.
	const propertiesOf = (type: string): Record<string, Json> => {
		const layer = descriptor?.tenant?.object_types?.[type];
		const out: Record<string, Json> = { ...(descriptor?.object_types?.[type]?.properties ?? {}), ...(layer?.properties ?? {}) };
		for (const [name, values] of Object.entries(layer?.values ?? {}) as [string, string[]][]) {
			if (out[name]) out[name] = { ...out[name], values: [...new Set([...(out[name].values ?? []), ...values])] };
		}
		return out;
	};
	// The agent's describe of every type, in calls of at most 20 types, merged.
	const describeAll = async (token = agent): Promise<Json> => {
		const types = Object.keys(descriptor?.object_types ?? {});
		let out: Json = { types: {}, actions: {} };
		for (let i = 0; i < types.length; i += 20) {
			const d = await toolData(`${prefix}_describe`, { types: types.slice(i, i + 20) }, token);
			out = { ...d, types: { ...out.types, ...d.types }, actions: { ...out.actions, ...(d.actions ?? {}) } };
		}
		return out;
	};
	// An object in_scope sees with a value in a sensitive property, as in_scope reads it.
	let sensitiveObject: Json | null | undefined;
	const findSensitive = async (): Promise<Json | null> => {
		if (sensitiveObject !== undefined) return sensitiveObject;
		const candidates: string[] = [];
		if (config.sensitive) candidates.push(config.sensitive);
		else
			for (const type of Object.keys(descriptor?.object_types ?? {}).filter((t) => sensitiveOf(t).length > 0)) {
				const found = await call("POST", `/v1/objects/${encodeURIComponent(type)}/search`, person, { limit: 20 });
				if (found.status === 200) candidates.push(...found.body.objects.map((o: Json) => o.ref));
			}
		sensitiveObject = null;
		for (const ref of candidates) {
			const got = await call("GET", objectPath(ref), person);
			must(got.status === 200, `${ref} isn't visible to in_scope (${got.status})`);
			const props = sensitiveOf(got.body.type).filter((p) => got.body.properties?.[p] != null);
			if (props.length > 0) {
				sensitiveObject = { ...got.body, sensitive: props };
				break;
			}
		}
		return sensitiveObject;
	};
	const autoApply = () => (manifest?.features ?? []).includes("auto_apply");
	const declaresSensitive = () => Object.keys(descriptor?.object_types ?? {}).some((t) => sensitiveOf(t).length > 0);
	const generatedNames = () => {
		const names = ["describe", "search", "get", "links", "propose", "activity", "withdraw"].map((t) => `${prefix}_${t}`);
		const tiers = Object.values(descriptor?.action_types ?? {}).map((a: Json) => a.agent);
		if (tiers.includes("undoable") || (autoApply() && tiers.includes("propose"))) names.push(`${prefix}_act`);
		return names;
	};

	// Search operators and counts, as each type's filter_ops and count_by say.
	const searchOf = (type: string, b: Json) => call("POST", `/v1/objects/${encodeURIComponent(type)}/search`, person, b);
	const totalOf = async (type: string, filter?: Json): Promise<number | undefined> => {
		const a = await searchOf(type, { limit: 1, ...(filter ? { filter } : {}) });
		must(a.status === 200, `a search of ${type} with ${JSON.stringify(filter)} answered ${a.status} ${a.text}`);
		return a.body.total_capped ? undefined : a.body.total;
	};
	const extraOps = ["ne", "not_in", "exists", "or"];
	// A property each operator can test, and a value of it: a non-sensitive enum with values, else a string.
	const probeOf = (type: string): { name: string; value: string } | undefined => {
		const props = Object.entries(propertiesOf(type)).filter(([, p]: [string, Json]) => !p.sensitivity);
		const e = props.find(([, p]: [string, Json]) => p.type === "enum" && (p.values ?? []).length > 0);
		if (e) return { name: e[0], value: e[1].values[0] };
		const str = props.find(([, p]: [string, Json]) => p.type === "string");
		return str ? { name: str[0], value: "conformance" } : undefined;
	};
	await check("filter_ops are what search takes", async () => {
		for (const [type, t] of Object.entries(descriptor.object_types) as [string, Json][]) {
			const ops: string[] = t.filter_ops ?? [];
			for (const base of ["eq", "in", "lt", "gt", "contains", "and"]) must(ops.includes(base), `${type}'s filter_ops leaves out ${base}`);
			const probe = probeOf(type);
			if (!probe) continue;
			const { name, value } = probe;
			const filters: Record<string, Json> = {
				ne: { property: name, op: "ne", value },
				not_in: { property: name, op: "not_in", value: [value] },
				exists: { property: name, op: "exists", value: true },
				or: { or: [{ property: name, op: "eq", value }] },
			};
			for (const op of extraOps) {
				const a = await searchOf(type, { limit: 1, filter: filters[op] });
				if (ops.includes(op)) must(a.status === 200, `${type} claims ${op}, but a search with it answered ${a.status} ${a.text}`);
				else must(a.status === 400 && a.body?.error === "filter_not_allowed", `${type} doesn't claim ${op}, but a search with it answered ${a.status} ${a.text}`);
			}
			// What they keep adds up: eq and ne, exists true and false, split the type.
			if (ops.includes("ne") && ops.includes("exists")) {
				const all = await totalOf(type);
				const eq = await totalOf(type, { property: name, op: "eq", value });
				const ne = await totalOf(type, filters.ne);
				const set = await totalOf(type, filters.exists);
				const unset = await totalOf(type, { property: name, op: "exists", value: false });
				if (all !== undefined && eq !== undefined && ne !== undefined && set !== undefined && unset !== undefined) {
					must(eq + ne === all, `${type}.${name}: eq ${eq} and ne ${ne} don't add up to ${all}`);
					must(set + unset === all, `${type}.${name}: exists true ${set} and false ${unset} don't add up to ${all}`);
				}
			}
		}
	});
	const countable = Object.entries(descriptor?.object_types ?? {}).find(([, t]: [string, Json]) => t.count_by === true)?.[0];
	await check(
		"count_by counts add up to the total",
		async () => {
			const type = countable as string;
			const name = Object.entries(propertiesOf(type)).find(([, p]: [string, Json]) => !p.sensitivity && (p.type === "boolean" || p.type === "enum"))?.[0];
			must(name, `${type} has count_by but no enum or boolean property to count by`);
			const a = await searchOf(type, { count_by: name, limit: 0 });
			must(a.status === 200 && Array.isArray(a.body.counts) && a.body.objects.length === 0, `count_by ${name} with limit 0 answered ${a.status} ${a.text.slice(0, 300)}`);
			if (!a.body.total_capped && !a.body.counts.some((c: Json) => c.capped)) {
				const sum = a.body.counts.reduce((n: number, c: Json) => n + c.count, 0);
				must(sum === a.body.total, `${type} by ${name}: counts add up to ${sum}, the total is ${a.body.total}`);
			}
			const other = Object.entries(descriptor.object_types).find(([, t]: [string, Json]) => t.count_by !== true)?.[0];
			if (other) {
				const refused = await searchOf(other, { count_by: probeOf(other)?.name ?? "x", limit: 0 });
				must(refused.status === 400, `count_by on ${other}, which can't count, answered ${refused.status}`);
			}
		},
		countable ? undefined : "no type says count_by",
	);
	const meType = Object.keys(descriptor?.object_types ?? {}).find((t) => Object.values(propertiesOf(t)).some((p: Json) => p.type === "ref" && p.to === "auth:user" && !p.sensitivity));
	await check(
		'"$me" stands for the caller on a reference to auth:user',
		async () => {
			const type = meType as string;
			const name = Object.entries(propertiesOf(type)).find(([, p]: [string, Json]) => p.type === "ref" && p.to === "auth:user" && !p.sensitivity)![0];
			const a = await searchOf(type, { limit: 100, filter: { property: name, op: "eq", value: "$me" } });
			must(a.status === 200, `${type}.${name} eq "$me" answered ${a.status} ${a.text}`);
			const values = new Set((a.body.objects as Json[]).map((o) => o.properties?.[name]));
			must(values.size <= 1 && [...values].every((v) => typeof v === "string" && v.startsWith("auth:user:")), `${type}.${name} eq "$me" found ${[...values]}`);
			if ((descriptor.object_types[type].filter_ops ?? []).includes("ne")) {
				const all = await totalOf(type);
				const ne = await totalOf(type, { property: name, op: "ne", value: "$me" });
				if (all !== undefined && ne !== undefined && !a.body.total_capped) must(a.body.total + ne === all, `"$me": eq ${a.body.total} and ne ${ne} don't add up to ${all}`);
			}
		},
		meType ? undefined : "no type has a reference to auth:user",
	);

	const withSearches = Object.entries(descriptor?.object_types ?? {}).filter(([, t]: [string, Json]) => Object.keys(t.searches ?? {}).length > 0);
	await check(
		"named searches run as declared, and an unknown name is refused",
		async () => {
			for (const [type, t] of withSearches as [string, Json][]) {
				for (const [name, s] of Object.entries(t.searches) as [string, Json][]) {
					const a = await tool(`${prefix}_search`, { type, named: name });
					must(a.data !== undefined, `${type}'s ${name} answered ${a.error ?? a.text.slice(0, 200)}`);
					// The same body sent as a search answers the same total: the name ran its own body.
					const direct = await searchOf(type, s.body);
					must(direct.status === 200, `${type}'s ${name} body as a search answered ${direct.status} ${direct.text.slice(0, 200)}`);
					must(a.data.total === direct.body.total, `${type}'s ${name} answered ${a.data.total} matches, its body ${direct.body.total}`);
				}
				const unknown = await tool(`${prefix}_search`, { type, named: "conformance_nothing" });
				must(unknown.error === "unknown_search" && Array.isArray(unknown.details?.allowed), `an unknown name answered ${unknown.error ?? "results"}`);
			}
		},
		withSearches.length > 0 ? undefined : "no type declares named searches",
	);

	await check("tools are generated and listed the same with no token and an agent's", async () => {
		const anonymous = await listTools();
		const names = anonymous.map((t) => t.name);
		for (const name of generatedNames()) must(names.includes(name), `tools/list has no ${name}`);
		if (!generatedNames().includes(`${prefix}_act`)) must(!names.includes(`${prefix}_act`), `${prefix}_act is listed with no action an agent may apply`);
		const withToken = await listTools(agent);
		must(JSON.stringify(withToken) === JSON.stringify(anonymous), "the list with an agent's token differs from the one with no token");
	});

	// A simulated run (openspec change improve-agent-setup) forwards a tool only when its listing
	// says readOnlyHint, so a generated tool that writes must never claim it.
	await check("generated tools that read say so, and tools that write don't", async () => {
		const reads = new Set(["search", "get", "describe", "links", "activity"]);
		const generated = new Set(generatedNames());
		for (const t of await listTools()) {
			if (!generated.has(t.name)) continue;
			const role = t.name.slice(prefix.length + 1);
			const hint = t.annotations?.readOnlyHint === true;
			must(hint === reads.has(role), `${t.name} has readOnlyHint ${hint}, and a ${role} tool ${reads.has(role) ? "only reads" : "can write"}`);
		}
	});

	await check("generated tools name their module and role in _meta, and no other tool does", async () => {
		const listed = await listTools();
		const generated = new Set(generatedNames());
		for (const t of listed) {
			const meta = t._meta?.["t10/ontology"];
			if (generated.has(t.name)) {
				const role = t.name.slice(prefix.length + 1);
				must(meta?.module === descriptor.module && meta?.tool === role, `${t.name}'s _meta["t10/ontology"] is ${JSON.stringify(meta)}, not {module: ${descriptor.module}, tool: ${role}}`);
			} else {
				must(meta === undefined, `${t.name}, not a generated tool, carries _meta["t10/ontology"]`);
			}
		}
		must(prefix !== "object", "the module's prefix is object, which the gateway reserves");
	});

	await check("tool results are marked as data", async () => {
		const a = await tool(`${prefix}_get`, { ref: config.visible });
		must(a.data !== undefined && a.data.ref === config.visible, `${prefix}_get answered outside <module_record>: ${a.text.slice(0, 200)}`);
		// A client such as Claude Code shows structuredContent to the agent in place of the text, so the record is all there is.
		must(a.structured === undefined, `${prefix}_get answered with structuredContent, which a client shows instead of the record: ${String(JSON.stringify(a.structured)).slice(0, 200)}`);
	});

	const visibleLinks = Object.keys(descriptor?.object_types?.[split(config.visible).type]?.links ?? {});
	await check(
		"get shows each link's total and first objects",
		async () => {
			const o = await toolData(`${prefix}_get`, { ref: config.visible });
			for (const link of visibleLinks) {
				const l = o.links?.[link];
				must(l && (typeof l.total === "number" || typeof l.error === "string") && Array.isArray(l.objects) && l.objects.length <= 5, `links.${link} is ${JSON.stringify(l)}`);
			}
		},
		visibleLinks.length > 0 ? undefined : "the visible object's type declares no link",
	);
	await check(
		"links follows a link with the person's rights",
		async () => {
			const page = await toolData(`${prefix}_links`, { ref: config.visible, link: visibleLinks[0] });
			must(Array.isArray(page.objects) && typeof page.total === "number", `${prefix}_links answered ${JSON.stringify(page).slice(0, 200)}`);
			const { module, type } = split(config.visible);
			const missing = await tool(`${prefix}_links`, { ref: `${module}:${type}:conformance-missing`, link: visibleLinks[0] });
			must(missing.error === "not_found", `an object nobody sees answered ${missing.error ?? "results"}`);
		},
		visibleLinks.length > 0 ? undefined : "the visible object's type declares no link",
	);
	await check("agent search lists only the actions allowed now", async () => {
		const { type, body: q } = config.search;
		const page = await toolData(`${prefix}_search`, { type, ...q });
		for (const o of page.objects as Json[]) {
			for (const a of o.actions as Json[]) {
				must(a.allowed === true, `${o.ref} lists ${a.action}, which isn't allowed`);
				must(descriptor.action_types[a.action]?.agent !== "never", `${o.ref} lists ${a.action}, whose tier is never`);
			}
		}
	});
	await check("activity lists the person's drafts, and withdraw dismisses one", async () => {
		const b = await body(config.apply);
		const drafted = await toolData(`${prefix}_propose`, { action: config.apply.action, ...(b.object ? { object: b.object } : {}), params: b.params });
		const id = drafted.proposal;
		const activity = await toolData(`${prefix}_activity`, {});
		must(Array.isArray(activity.done) && (activity.drafts as Json[]).some((d) => d.id === id), `${prefix}_activity doesn't list the draft ${id}`);
		await toolData(`${prefix}_withdraw`, { proposal_id: id });
		const again = await tool(`${prefix}_withdraw`, { proposal_id: id });
		must(again.error === "proposal_closed", `withdrawing it again answered ${again.error ?? "a result"}`);
	});
	const batchOf = async (n: number, extra: Json[] = []): Promise<Json[]> => {
		const b = await body(config.apply);
		const one = { action: config.apply.action, ...(b.object ? { object: b.object } : {}), params: b.params };
		return [...Array.from({ length: n }, () => one), ...extra];
	};
	const openCount = async () => ((await call("GET", "/v1/proposals", person)).body?.proposals ?? []).length;
	await check("a batch is one group, and a refused batch stores nothing", async () => {
		const before = await openCount();
		const refused = await tool(`${prefix}_propose`, { title: "Conformance refused batch", drafts: await batchOf(1, [{ action: "conformance.nothing", params: {} }]) });
		must(refused.error === "invalid_params" && Array.isArray(refused.details?.drafts) && refused.details.drafts[0]?.index === 1, `a batch with an unknown action answered ${refused.text.slice(0, 300)}`);
		must((await openCount()) === before, "a refused batch stored drafts");
		const made = await toolData(`${prefix}_propose`, { title: "Conformance batch", drafts: await batchOf(2) });
		must(typeof made.group?.id === "string" && made.group.title === "Conformance batch" && made.proposals?.length === 2, `a batch answered ${JSON.stringify(made)}`);
		const listed = (await call("GET", "/v1/proposals", person)).body.proposals.filter((p: Json) => p.group?.id === made.group.id);
		must(listed.length === 2, `GET /v1/proposals lists ${listed.length} drafts with the group`);
		const both = await tool(`${prefix}_propose`, { action: config.apply.action, title: "x", drafts: await batchOf(2) });
		must(both.error === "invalid_arguments", `action and drafts together answered ${both.error ?? "a draft"}`);
	});
	await check("a group confirm answers every draft and applies each it can", async () => {
		const made = await toolData(`${prefix}_propose`, { title: "Conformance confirm", drafts: await batchOf(2) });
		const other = await call("POST", `/v1/proposals/groups/${encodeURIComponent(made.group.id)}/confirm`, outsider);
		must(other.status === 404, `someone else's group confirm answered ${other.status}`);
		const done = await call("POST", `/v1/proposals/groups/${encodeURIComponent(made.group.id)}/confirm`, person);
		must(done.status === 200 && done.body.results?.length === 2 && done.body.results.every((r: Json) => r.object), `the group confirm answered ${done.status} ${done.text.slice(0, 300)}`);
		const again = await call("POST", `/v1/proposals/groups/${encodeURIComponent(made.group.id)}/dismiss`, person);
		must(again.status === 409 && again.body?.error === "proposal_closed", `dismissing a confirmed group answered ${again.status}`);
		if (config.apply.object) {
			// Someone changes the object first: every draft is answered, and any refused, such as stale, is kept open.
			const stale = await toolData(`${prefix}_propose`, { title: "Conformance stale", drafts: await batchOf(2) });
			must((await apply(config.apply)).status === 200, "applying the apply fixture failed");
			const answered = await call("POST", `/v1/proposals/groups/${encodeURIComponent(stale.group.id)}/confirm`, person);
			must(answered.status === 200 && answered.body.results?.length === 2, `a group whose object changed answered ${answered.text.slice(0, 300)}`);
			const kept = answered.body.results.filter((r: Json) => r.error).map((r: Json) => r.proposal);
			const open = (await call("GET", "/v1/proposals", person)).body.proposals.map((p: Json) => p.id);
			must(answered.body.results.every((r: Json) => r.object || r.error), "a draft is answered with neither its object nor its refusal");
			must(kept.every((id: string) => open.includes(id)), `refused drafts ${kept} aren't all kept open`);
			await call("POST", `/v1/proposals/groups/${encodeURIComponent(stale.group.id)}/dismiss`, person);
		}
	});
	await check("a group dismiss closes its open drafts, and withdraw takes a group", async () => {
		const made = await toolData(`${prefix}_propose`, { title: "Conformance dismiss", drafts: await batchOf(2) });
		const dismissed = await call("POST", `/v1/proposals/groups/${encodeURIComponent(made.group.id)}/dismiss`, person);
		must(dismissed.status === 200 && dismissed.body.dismissed?.length === 2, `the group dismiss answered ${dismissed.text.slice(0, 300)}`);
		const second = await toolData(`${prefix}_propose`, { title: "Conformance withdraw", drafts: await batchOf(2) });
		const withdrawn = await toolData(`${prefix}_withdraw`, { group_id: second.group.id });
		must(withdrawn.withdrawn?.length === 2, `withdrawing a group answered ${JSON.stringify(withdrawn)}`);
		const closed = (await toolData(`${prefix}_activity`, {})).closed.filter((e: Json) => e.group?.id === second.group.id && e.status === "withdrawn");
		must(closed.length === 2, `activity lists ${closed.length} of the group withdrawn`);
	});

	await check("activity reports how drafts ended, an agent's withdrawal apart from the person's dismissal", async () => {
		const b = await body(config.apply);
		const draft = async () => (await toolData(`${prefix}_propose`, { action: config.apply.action, ...(b.object ? { object: b.object } : {}), params: b.params })).proposal;
		const dismissed = await draft();
		const withdrawn = await draft();
		const d = await call("POST", `/v1/proposals/${encodeURIComponent(dismissed)}/dismiss`, person);
		must(d.status === 200, `dismissing a draft answered ${d.status} ${d.text}`);
		await toolData(`${prefix}_withdraw`, { proposal_id: withdrawn });
		const activity = await toolData(`${prefix}_activity`, {});
		must(Array.isArray(activity.closed), `${prefix}_activity has no closed`);
		const status = (id: string) => (activity.closed as Json[]).find((e) => e.id === id);
		must(status(dismissed)?.status === "dismissed" && status(dismissed)?.closed_at, `the dismissed draft is ${JSON.stringify(status(dismissed))}`);
		must(status(withdrawn)?.status === "withdrawn" && status(withdrawn)?.closed_at, `the withdrawn draft is ${JSON.stringify(status(withdrawn))}`);
		must(!(activity.drafts as Json[]).some((e) => e.id === dismissed || e.id === withdrawn), "a closed draft is still among drafts");
	});

	await check("describe leaves out the actions agents may not take", async () => {
		const d = await describeAll();
		must(d.types && !("tenant" in d) && !("action_types" in d) && !("object_types" in d), `${prefix}_describe answers the descriptor's shape, not an agent's`);
		for (const [name, a] of Object.entries(d.actions ?? {}) as [string, Json][]) must(a.tier !== "never", `it lists ${name}, whose tier is never`);
		for (const name of descriptor.restricted ?? []) must(!(name in (d.actions ?? {})), `it lists ${name}, which is restricted`);
	});

	await check("describe answers an index, or the types asked for with the tenant layer in them", async () => {
		const index = await toolData(`${prefix}_describe`, {});
		for (const type of Object.keys(descriptor.object_types)) {
			const t = index.types?.[type];
			must(t && typeof t.label === "string" && Array.isArray(t.actions), `the index has no ${type} with its label and actions`);
			must(t.properties === undefined, `the index answers ${type}'s properties`);
		}
		must(index.actions === undefined, "the index answers actions");
		const type = split(config.visible).type;
		const one = await toolData(`${prefix}_describe`, { types: [type] });
		must(Object.keys(one.types ?? {}).join() === type, `asked for ${type}, it answered ${Object.keys(one.types ?? {})}`);
		must(!("tenant" in one), "it answers a tenant section");
		for (const [name, p] of Object.entries(propertiesOf(type)) as [string, Json][]) {
			const got = one.types[type].properties?.[name];
			must(got?.type === p.type, `${type}.${name} is ${JSON.stringify(got)}`);
			must(JSON.stringify(got.values ?? []) === JSON.stringify(p.values ?? []), `${type}.${name}'s values are ${JSON.stringify(got.values)}, the merged ones ${JSON.stringify(p.values)}`);
		}
		for (const [action, a] of Object.entries(one.actions ?? {}) as [string, Json][]) {
			must(a.on === type || (!a.on && action.startsWith(`${type}.`)), `asked for ${type}, it answers ${action}`);
			for (const [name, p] of Object.entries(paramsOf(action)) as [string, Json][]) {
				if (p.transition) continue; // the agent's are those it may take
				must(JSON.stringify(a.params?.[name]?.values ?? []) === JSON.stringify(p.values ?? []), `${action}.${name}'s values are ${JSON.stringify(a.params?.[name]?.values)}, the merged ones ${JSON.stringify(p.values)}`);
			}
		}
		const zh = await tool(`${prefix}_describe`, { types: [type], language: "zh" });
		must(zh.data && !/"(label|name)_zh"/.test(zh.text), `language zh still answers both languages' labels`);
		const unknown = await tool(`${prefix}_describe`, { types: ["conformance_nothing"] });
		must(unknown.error === "unknown_type", `an unknown type answered ${unknown.error ?? "results"}`);
	});

	const never = Object.entries(descriptor?.action_types ?? {}).find(([, a]: [string, Json]) => a.agent === "never");
	await check(
		"agents can't draft an action whose tier is never",
		async () => {
			const [name, a] = never as [string, Json];
			let object: string | undefined;
			if (a.on) {
				const found = await call("POST", `/v1/objects/${encodeURIComponent(a.on)}/search`, person, { limit: 1 });
				object = found.status === 200 ? found.body.objects[0]?.ref : undefined;
			}
			const before = await call("GET", "/v1/proposals", person);
			const got = await tool(`${prefix}_propose`, { action: name, ...(object ? { object } : {}), params: {} });
			must(got.error === "not_allowed_for_agents", `${prefix}_propose of ${name} answered ${got.error ?? "a draft"}`);
			const after = await call("GET", "/v1/proposals", person);
			must(after.body?.proposals?.length === before.body?.proposals?.length, "a draft was stored");
		},
		never ? undefined : "the descriptor declares no action with tier never",
	);

	await check(
		"agents get every sensitive value masked",
		async () => {
			const o = await findSensitive();
			must(o, "no object in_scope sees has a value in a sensitive property: name one as `sensitive` in the config");
			const seen = await toolData(`${prefix}_get`, { ref: o.ref });
			for (const p of o.sensitive) {
				const v = seen.properties?.[p];
				must(v == null || JSON.stringify(v) !== JSON.stringify(o.properties[p]), `${prefix}_get answers ${o.type}.${p} unmasked`);
			}
			const titleProp = descriptor.object_types[o.type]?.title;
			if (o.sensitive.includes(titleProp)) must(seen.title !== o.title, `${prefix}_get answers ${o.type}'s title, ${titleProp}, unmasked`);
		},
		declaresSensitive() ? undefined : "the descriptor declares no sensitive property",
	);

	await check(
		"agents can't filter or sort on a sensitive property",
		async () => {
			const o = await findSensitive();
			const type: string = o?.type ?? Object.keys(descriptor.object_types).find((t) => sensitiveOf(t).length > 0);
			const p: string = o?.sensitive[0] ?? sensitiveOf(type)[0];
			const value = o?.properties?.[p] ?? "x";
			const filtered = await tool(`${prefix}_search`, { type, filter: { property: p, op: "eq", value } });
			must(filtered.error === "filter_not_allowed", `a filter on ${type}.${p} answered ${filtered.error ?? "results"}`);
			const sorted = await tool(`${prefix}_search`, { type, sort: { property: p } });
			must(sorted.error === "filter_not_allowed", `a sort on ${type}.${p} answered ${sorted.error ?? "results"}`);
		},
		declaresSensitive() ? undefined : "the descriptor declares no sensitive property",
	);

	await check(
		"each tool needs its grant action",
		async () => {
			const readOnly = config.tokens.agent_read_only as string;
			await toolData(`${prefix}_get`, { ref: config.visible }, readOnly);
			const before = await call("GET", "/v1/proposals", person);
			const got = await tool(`${prefix}_propose`, { action: config.apply.action, object: await resolveRef(config.apply.object), params: (await body(config.apply)).params }, readOnly);
			must(got.error === "forbidden" || got.status === 403, `${prefix}_propose with only ${prefix}:read answered ${got.error ?? "a draft"}`);
			const after = await call("GET", "/v1/proposals", person);
			must(after.body?.proposals?.length === before.body?.proposals?.length, "a draft was stored");
		},
		config.tokens.agent_read_only ? undefined : "the config names no tokens.agent_read_only",
	);

	await check("tool errors keep their first line, with details as data an agent may see", async () => {
		const unknown = await tool(`${prefix}_propose`, { action: "conformance.nothing", params: {} });
		must(unknown.error === "unknown_action" && Array.isArray(unknown.details?.allowed), `an unknown action answered ${unknown.text.slice(0, 300)}`);
		for (const name of unknown.details.allowed) {
			const a = descriptor.action_types[name];
			must(a && a.agent !== "never", `its allowed names ${name}, which an agent may not take`);
		}
		const c = await enumCase();
		if (c) {
			const refused = await tool(`${prefix}_propose`, { action: c.action, object: c.object, params: { [c.param]: `conformance-${randomUUID()}` } });
			const e = (refused.details?.errors ?? []).find((x: Json) => x.param === c.param);
			must(refused.error === "invalid_params" && e?.code === "not_allowed" && Array.isArray(e.allowed), `a value outside ${c.param} answered ${refused.text.slice(0, 300)}`);
		}
		for (const type of Object.keys(descriptor.object_types).filter((t) => sensitiveOf(t).length > 0)) {
			const p = await tool(`${prefix}_search`, { type, filter: { property: "conformance_nothing", op: "eq", value: 1 } });
			must(Array.isArray(p.details?.allowed), `an unknown property of ${type} answered ${p.text.slice(0, 300)}`);
			for (const name of sensitiveOf(type)) must(!p.details.allowed.includes(name), `its allowed names ${type}.${name}, which is sensitive`);
		}
	});

	// Transitions: a parameter that picks one takes only what's open, and leaves its property at its to.
	const transitionActions = Object.entries(descriptor?.action_types ?? {}).flatMap(([action, a]: [string, Json]) =>
		Object.entries(a.params ?? {})
			.filter(([, p]: [string, Json]) => p.transition)
			.map(([param, p]: [string, Json]) => ({ action, on: a.on as string, param, prop: p.transition as string })),
	);
	// Objects in_scope sees with a transition open, as {object, action, param, prop, open}.
	const openTransitions = async () => {
		const found: Json[] = [];
		for (const t of transitionActions) {
			for (const o of await objectsOf(t.on)) {
				const entry = o.actions.find((s: Json) => s.action === t.action);
				if (entry?.allowed && entry.open?.[t.param]?.length > 0) found.push({ ...t, object: o, open: entry.open[t.param] });
			}
		}
		return found;
	};
	const noTransitions = transitionActions.length > 0 ? undefined : "the descriptor declares no parameter that picks a transition";
	await check(
		"open transitions match the object's state and variant, and others are refused",
		async () => {
			const found = await openTransitions();
			must(found.length > 0, "no object in_scope sees has a transition open");
			for (const f of found) {
				const value = f.object.properties[f.prop];
				const variant = f.object.properties[descriptor.object_types[f.on]?.variant_by];
				const declared = transitionsOf(f.on, f.prop);
				for (const id of f.open) {
					const t = declared.find((x) => x.id === id && (x.variant === undefined || x.variant === variant));
					must(t, `${f.object.ref}'s ${f.action} opens ${id}, which ${f.on}.${f.prop} doesn't declare for its variant ${variant}`);
					must(t.from.includes(value), `${f.object.ref}'s ${f.action} opens ${id}, whose from ${JSON.stringify(t.from)} doesn't hold its ${f.prop} ${value}`);
				}
				const other = declared.find((x) => !f.open.includes(x.id));
				if (other) {
					const refused = errorOn(await validate(f.action, f.object.ref, { [f.param]: other.id }), f.param);
					must(refused?.code === "not_allowed" && same(refused.allowed, f.open), `${f.action} with ${other.id} on ${f.object.ref} answered ${JSON.stringify(refused)}, not not_allowed with ${JSON.stringify(f.open)}`);
				}
			}
		},
		noTransitions,
	);
	// A transition closed to agents that in_scope may take on an object.
	let closed: Json | undefined;
	for (const f of noTransitions ? [] : await openTransitions()) {
		const id = f.open.find((x: string) => transitionsOf(f.on, f.prop).some((t) => t.id === x && t.agent === "never"));
		if (id && !closed) closed = { ...f, id };
	}
	await check(
		"a transition closed to agents is refused and unnamed for them",
		async () => {
			const d = await toolData(`${prefix}_describe`, { types: [closed.on] });
			must(!(d.types?.[closed.on]?.transitions?.[closed.prop] ?? []).some((t: Json) => t.id === closed.id), `${prefix}_describe names ${closed.id}, which is closed to agents`);
			const got = await toolData(`${prefix}_get`, { ref: closed.object.ref });
			const entry = (got.actions ?? []).find((a: Json) => a.action === closed.action);
			must(!(entry?.open?.[closed.param] ?? []).includes(closed.id), `${prefix}_get opens ${closed.id} to an agent`);
			const before = await call("GET", "/v1/proposals", person);
			const drafted = await tool(`${prefix}_propose`, { action: closed.action, object: closed.object.ref, params: { [closed.param]: closed.id } });
			must(drafted.error === "not_allowed_for_agents", `${prefix}_propose of ${closed.id} answered ${drafted.error ?? "a draft"}`);
			const after = await call("GET", "/v1/proposals", person);
			must(after.body?.proposals?.length === before.body?.proposals?.length, "a draft was stored");
			if (autoApply() && config.tokens.agent_apply) {
				const acted = await tool(`${prefix}_act`, { action: closed.action, object: closed.object.ref, revision: closed.object.revision, params: { [closed.param]: closed.id }, request_id: `conformance-${randomUUID()}` }, config.tokens.agent_apply);
				must(acted.error === "not_allowed_for_agents", `${prefix}_act of ${closed.id} with ${prefix}:apply answered ${acted.error ?? "a result"}`);
			}
		},
		noTransitions ?? (closed ? undefined : "no object in_scope sees has a transition closed to agents open"),
	);
	await check(
		"a transition leaves its property at its to",
		async () => {
			const [f] = await openTransitions();
			must(f, "no object in_scope sees has a transition open");
			const id = f.open[0];
			const variant = f.object.properties[descriptor.object_types[f.on]?.variant_by];
			const t = transitionsOf(f.on, f.prop).find((x) => x.id === id && (x.variant === undefined || x.variant === variant));
			const applied = await call("POST", `/v1/actions/${encodeURIComponent(f.action)}/apply`, person, { object: f.object.ref, revision: f.object.revision, params: { [f.param]: id } }, { "idempotency-key": `conformance-${randomUUID()}` });
			must(applied.status === 200, `applying ${id} on ${f.object.ref} answered ${applied.status} ${applied.text}`);
			const got = await call("GET", objectPath(f.object.ref), person);
			must(got.body?.properties?.[f.prop] === t.to, `after ${id}, ${f.object.ref}'s ${f.prop} is ${got.body?.properties?.[f.prop]}, not ${t.to}`);
		},
		noTransitions,
	);
	// Actions with a label parameter of two values or more, for the check that the value changes nothing else.
	const labelled = Object.entries(descriptor?.action_types ?? {}).flatMap(([action, a]: [string, Json]) => {
		if (!a.on) return [];
		const params = paramsOf(action);
		const param = Object.keys(params).find((k) => params[k].label === true && params[k].values.length >= 2);
		return param ? [{ action, on: a.on as string, param, params }] : [];
	});
	await check(
		"a label parameter's value leaves the object's enum properties the same",
		async () => {
			let tried = 0;
			for (const l of labelled) {
				const o = (await objectsOf(l.on)).find((x) => x.actions.some((s: Json) => s.action === l.action && s.allowed && !s.open?.[l.param]));
				if (!o) continue;
				const enums = Object.entries(descriptor.object_types[l.on].properties).filter(([, p]: [string, Json]) => p.type === "enum" && !p.derived).map(([k]) => k);
				const fill: Record<string, Json> = {};
				for (const [k, p] of Object.entries(l.params) as [string, Json][]) {
					if (!p.required || k === l.param) continue;
					fill[k] = p.type === "enum" ? p.values[0] : p.type === "string" || p.type === "text" ? "Conformance" : undefined;
				}
				if (Object.values(fill).some((v) => v === undefined)) continue;
				const ends: string[] = [];
				for (const value of l.params[l.param].values.slice(0, 2)) {
					const now = await call("GET", objectPath(o.ref), person);
					const a = await call("POST", `/v1/actions/${encodeURIComponent(l.action)}/apply`, person, { object: o.ref, revision: now.body.revision, params: { ...fill, [l.param]: value } }, { "idempotency-key": `conformance-${randomUUID()}` });
					must(a.status === 200, `${l.action} with ${l.param} ${value} answered ${a.status} ${a.text}`);
					const after = await call("GET", objectPath(o.ref), person);
					ends.push(JSON.stringify(enums.map((k) => after.body.properties?.[k])));
				}
				must(ends[0] === ends[1], `${l.action}'s ${l.param} decides ${o.ref}'s ${enums.join(", ")}: ${ends[0]} then ${ends[1]}`);
				tried++;
			}
			must(tried > 0, "no object in_scope sees takes an action with a label parameter");
		},
		labelled.length > 0 ? undefined : "the descriptor declares no label parameter with two values",
	);
	await check(
		"a broken tenant layer is served partially",
		async () => {
			const { token, type } = config.partial!;
			const d = await call("GET", "/v1/ontology", token);
			must(d.status === 200 && d.body?.tenant?.partial === true, `the broken tenant's descriptor answered ${d.status}, partial ${d.body?.tenant?.partial}`);
			const errors = checkDescriptor(d.body);
			must(errors.length === 0, `its partial descriptor breaks the rules: ${errors.join("; ")}`);
			const s = await call("POST", `/v1/objects/${encodeURIComponent(type)}/search`, token, {});
			must(s.status === 200, `a search there answered ${s.status} ${s.text}`);
			must(!("partial" in (descriptor?.tenant ?? {})), "in_scope's sound layer is marked partial");
		},
		config.partial ? undefined : "the config names no partial tenant",
	);

	// Auto-apply: a person can let their assistant apply propose actions, which the grant carries as <prefix>:apply.
	const applier = config.tokens.agent_apply as string;
	const noAutoApply = !autoApply() ? "the manifest doesn't list auto_apply" : !applier ? "the config names no tokens.agent_apply" : undefined;
	const doneList = async (token: string): Promise<Json[]> => {
		const l = await call("GET", "/v1/done", token);
		must(l.status === 200 && Array.isArray(l.body?.done), `GET /v1/done answered ${l.status} ${l.text}`);
		return l.body.done;
	};
	const act = async (c: ActionCase, token: string) => {
		const b = await body(c);
		return tool(`${prefix}_act`, { action: c.action, ...(b.object ? { object: b.object, revision: b.revision } : {}), params: b.params, request_id: `conformance-${randomUUID()}` }, token);
	};

	await check(
		"act with check validates and changes nothing",
		async () => {
			const c = config.auto_apply!;
			const b = await body(c);
			const checked = await toolData(`${prefix}_act`, { action: c.action, ...(b.object ? { object: b.object, revision: b.revision } : {}), params: b.params, check: true }, applier);
			must(checked.valid === true && Array.isArray(checked.errors), `a check of the auto_apply fixture answered ${JSON.stringify(checked).slice(0, 200)}`);
			if (b.object) {
				const after = await call("GET", objectPath(b.object), person);
				must(after.body?.revision === b.revision, `a check moved ${b.object} from revision ${b.revision} to ${after.body?.revision}`);
			}
		},
		noAutoApply,
	);

	await check(
		"describe marks the actions this agent may apply",
		async () => {
			const plain = await describeAll();
			const allowed = await describeAll(applier);
			for (const [name, a] of Object.entries(allowed.actions ?? {}) as [string, Json][]) {
				must(typeof a.agent_applies === "boolean", `${name} has no agent_applies`);
				if (a.tier === "propose") {
					must(a.agent_applies === true, `${name} isn't agent_applies for an agent whose grant holds ${prefix}:apply`);
					must(plain.actions?.[name]?.agent_applies === false, `${name} is agent_applies for an agent whose grant doesn't hold ${prefix}:apply`);
				}
			}
		},
		noAutoApply,
	);

	await check(
		"agents apply a propose action only with <prefix>:apply, with no draft",
		async () => {
			const c = config.auto_apply!;
			must(descriptor.action_types?.[c.action]?.agent === "propose", `auto_apply's ${c.action} isn't a propose action`);
			const without = await act(c, agent);
			must(without.error === "not_allowed_for_agents", `${prefix}_act without ${prefix}:apply answered ${without.error ?? "a result"}`);
			const before = await call("GET", "/v1/proposals", person);
			const got = await act(c, applier);
			must(got.data !== undefined, `${prefix}_act with ${prefix}:apply answered ${got.error ? `error ${got.error}` : got.text.slice(0, 200)}`);
			must(!got.data.undo, "an applied propose action answered an undo ID");
			const after = await call("GET", "/v1/proposals", person);
			must(after.body?.proposals?.length === before.body?.proposals?.length, "a draft was stored");
			const done = await doneList(person);
			must(done.some((d) => d.action === c.action && d.agent && !d.undo_id), `GET /v1/done doesn't list the applied ${c.action}`);
		},
		noAutoApply ?? (config.auto_apply ? undefined : "the config names no auto_apply action"),
	);

	await check(
		"agents never apply an action whose tier is never, even with <prefix>:apply",
		async () => {
			const [name, a] = never as [string, Json];
			let object: string | undefined;
			let revision: number | undefined;
			if (a.on) {
				const found = await call("POST", `/v1/objects/${encodeURIComponent(a.on)}/search`, person, { limit: 1 });
				object = found.status === 200 ? found.body.objects[0]?.ref : undefined;
				revision = found.status === 200 ? found.body.objects[0]?.revision : undefined;
			}
			const got = await tool(`${prefix}_act`, { action: name, ...(object ? { object, revision } : {}), params: {}, request_id: `conformance-${randomUUID()}` }, applier);
			must(got.error === "not_allowed_for_agents", `${prefix}_act of ${name} answered ${got.error ?? "a result"}`);
		},
		noAutoApply ?? (never ? undefined : "the descriptor declares no action with tier never"),
	);

	await check(
		"done lists what agents did, for their person only",
		async () => {
			const c = config.undo ?? config.auto_apply!;
			const got = await act(c, applier);
			must(got.data !== undefined, `${prefix}_act answered ${got.error ? `error ${got.error}` : got.text.slice(0, 200)}`);
			const mine = await doneList(person);
			const entry = mine[0];
			must(entry && entry.action === c.action && typeof entry.agent === "string" && entry.agent !== "", `GET /v1/done's newest entry is ${JSON.stringify(entry)}, not ${c.action} with its agent`);
			if (got.data.undo) must(entry.undo_id === got.data.undo.id && Date.parse(entry.undo_expires_at) > Date.now(), "the entry doesn't carry its undo ID and window");
			must(!(await doneList(outsider)).some((d) => d.id === entry.id), "GET /v1/done lists another person's entry");
			must((await call("GET", "/v1/done", agent)).status === 401, "a delegated token read GET /v1/done");
		},
		noAutoApply ?? (config.undo || config.auto_apply ? undefined : "the config names no undo or auto_apply action"),
	);

	await check(
		"withdraw undoes what an agent applied, and only that",
		async () => {
			const got = await act(config.undo!, applier);
			must(got.data?.undo?.id, `${prefix}_act answered ${got.error ? `error ${got.error}` : got.text.slice(0, 200)}`);
			const id = got.data.undo.id;
			if (config.tokens.agent_read_only) {
				const refused = await tool(`${prefix}_withdraw`, { undo_id: id }, config.tokens.agent_read_only);
				must(refused.error === "forbidden" || refused.status === 403, `withdraw with only ${prefix}:read answered ${refused.error ?? "a result"}`);
			}
			await toolData(`${prefix}_withdraw`, { undo_id: id }, applier);
			must(!(await call("GET", "/v1/undo", person)).body.undo.some((u: Json) => u.id === id), "GET /v1/undo still lists what the agent undid");
			const own = await apply(config.undo!, person, `conformance-${randomUUID()}`);
			must(own.status === 200 && own.body?.undo?.id, `the person's apply answered ${own.status} ${own.text}`);
			const theirs = await tool(`${prefix}_withdraw`, { undo_id: own.body.undo.id }, applier);
			must(theirs.error === "not_found", `withdrawing what the person applied answered ${theirs.error ?? "a result"}`);
		},
		!config.undo ? "the config names no undoable action" : !applier ? "the config names no tokens.agent_apply" : undefined,
	);
	return failed;
}

const here = fileURLToPath(new URL(".", import.meta.url));

// The check each of the stub's -break modes must fail.
const breaks: Record<string, string> = {
	scope: "search applies scope",
	paging: "search applies scope",
	hidden: "objects a caller can't reach",
	"unknown-type": "unknown types",
	resolve: "resolve leaves out",
	delegated: "delegated tokens are refused on object routes",
	forbidden: "apply answers 403",
	"wrong-state": "apply answers 409 wrong_state",
	stale: "apply answers 409 stale_revision",
	replay: "idempotent actions replay",
	"undo-owner": "undo works by ID",
	"undo-list": "undo works by ID",
	"undo-conflict": "undo after a dependent change",
	tier: "descriptor meets the schema",
	undoable: "descriptor meets the schema",
	"tenant-action": "descriptor meets the schema",
	label: "descriptor meets the schema",
	events: "descriptor's events",
	interface: "descriptor meets the schema",
	"tools-tenant": "tools are generated and listed the same",
	"agent-never": "describe leaves out the actions agents may not take",
	"agent-mask": "agents get every sensitive value masked",
	"agent-filter": "agents can't filter or sort on a sensitive property",
	"agent-grant": "each tool needs its grant action",
	"agent-data": "tool results are marked as data",
	"agent-structured": "tool results are marked as data",
	"agent-applies": "describe marks the actions this agent may apply",
	"agent-apply": "agents apply a propose action only with <prefix>:apply",
	"agent-apply-never": "agents never apply an action whose tier is never",
	"done-list": "done lists what agents did",
	"done-owner": "done lists what agents did",
	"done-delegated": "done lists what agents did",
	total: "search answers a total",
	"agent-links": "get shows each link's total",
	"agent-lean": "agent search lists only the actions allowed now",
	"withdraw-owner": "withdraw undoes what an agent applied",
	expected: "parameter errors say what would fit",
	"allowed-values": "parameter errors say what would fit",
	"unknown-param": "parameter errors say what would fit",
	"stale-revision": "stale_revision names the current revision",
	open: "open values validate",
	when: "a declared when matches",
	"when-check": "descriptor meets the schema",
	"value-info": "descriptor meets the schema",
	"unknown-names": "unknown names list the known ones",
	"tool-details": "tool errors keep their first line",
	"tool-leak": "tool errors keep their first line",
	"transition-open": "open transitions match",
	"transition-to": "a transition leaves its property at its to",
	"transition-agent": "a transition closed to agents",
	"transition-label": "descriptor meets the schema",
	"label-effect": "a label parameter's value",
	partial: "a broken tenant layer is served partially",
	"filter-ops": "filter_ops are what search takes",
	"count-by": "count_by counts add up to the total",
	"closed-status": "activity reports how drafts ended",
	"tool-meta": "generated tools name their module and role in _meta",
	"read-only": "generated tools that read say so, and tools that write don't",
	"group-stop": "a group confirm answers every draft",
	"batch-partial": "a batch is one group, and a refused batch stores nothing",
	"named-ignored": "named searches run as declared",
	"check-applies": "act with check validates and changes nothing",
};

// Configs that don't fit the unbroken stub, and the check each must fail first.
const configBreaks: Record<string, [(c: Config) => Config, string]> = {
	"fixture-forbidden": [(c) => ({ ...c, forbidden: c.apply }), "the config's fixtures fit"],
	"fixture-wrong-state": [(c) => ({ ...c, wrong_state: c.apply }), "the config's fixtures fit"],
	"fixture-apply": [(c) => ({ ...c, apply: c.wrong_state }), "the config's fixtures fit"],
};

async function freePort(): Promise<number> {
	return new Promise((resolve) => {
		const s = createServer().listen(0, "127.0.0.1", () => {
			const port = (s.address() as { port: number }).port;
			s.close(() => resolve(port));
		});
	});
}

async function withStub<T>(binary: string, rule: string, run: (base: string) => Promise<T>): Promise<T> {
	const port = await freePort();
	const child: ChildProcess = spawn(binary, ["-addr", `127.0.0.1:${port}`, ...(rule ? ["-break", rule] : [])], { stdio: "ignore" });
	const base = `http://127.0.0.1:${port}`;
	try {
		for (let i = 0; ; i++) {
			try {
				await fetch(`${base}/v1/module`);
				break;
			} catch {
				if (i > 100) throw new Error("the stub didn't start");
				await new Promise((r) => setTimeout(r, 50));
			}
		}
		return await run(base);
	} finally {
		child.kill();
	}
}

async function selfTest(): Promise<number> {
	const modkit = join(here, "../../t10-modkit");
	const dir = mkdtempSync(join(tmpdir(), "ontology-stub-"));
	const binary = join(dir, "stub");
	try {
		execFileSync("go", ["build", "-o", binary, "./ontology/testdata/ledgermod/stub"], { cwd: modkit, stdio: "inherit" });
		const config = JSON.parse(readFileSync(join(here, "testdata/stub.json"), "utf8")) as Config;
		let bad = 0;
		const clean = await withStub(binary, "", (base) => runSuite(base, config));
		if (clean.length > 0) {
			bad++;
			console.error(`the unbroken stub fails:\n  ${clean.join("\n  ")}`);
		}
		for (const [rule, [broken, want]] of Object.entries(configBreaks)) {
			const failed = await withStub(binary, "", (base) => runSuite(base, broken(structuredClone(config))));
			if (!failed[0]?.startsWith(want)) {
				bad++;
				console.error(`config break ${rule} should fail "${want}" first, but failed: ${failed.join("; ") || "nothing"}`);
			}
		}
		for (const [rule, want] of Object.entries(breaks)) {
			const failed = await withStub(binary, rule, (base) => runSuite(base, config));
			if (!failed.some((f) => f.startsWith(want))) {
				bad++;
				console.error(`-break ${rule} should fail "${want}", but failed: ${failed.join("; ") || "nothing"}`);
			}
		}
		console.log(bad === 0 ? `ontology conformance self-test passed (${Object.keys(breaks).length} broken stubs and ${Object.keys(configBreaks).length} broken configs caught)` : `ontology conformance self-test: ${bad} wrong`);
		return bad === 0 ? 0 : 1;
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}

if (process.argv[1] !== undefined && fileURLToPath(import.meta.url) === process.argv[1]) {
	const args = process.argv.slice(2);
	if (args[0] === "--self-test") process.exit(await selfTest());
	if (args.length !== 2) {
		console.error("usage: conformance.ts <module URL> <config.json> | --self-test");
		process.exit(2);
	}
	const failed = await runSuite(args[0].replace(/\/+$/, ""), JSON.parse(readFileSync(args[1], "utf8")), console.log);
	console.log(failed.length === 0 ? "ontology conformance passed" : `ontology conformance: ${failed.length} failed`);
	process.exit(failed.length === 0 ? 0 : 1);
}
