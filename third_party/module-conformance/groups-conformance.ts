/**
 * Black-box checks of the module contract's optional `groups` feature (README.md, "Groups"). It speaks only HTTP to a
 * module, so a module in any language can run it:
 *
 *   node contracts/module/groups-conformance.ts <module URL> <config.json>
 *   node contracts/module/groups-conformance.ts --self-test   # against its own stub, unbroken and broken each way
 *
 * The config gives:
 *   module: the module's ID, the first segment of its references;
 *   tenant: the tenant to ask about;
 *   tokens: reader (a service token the module lists in GROUP_READERS), not_reader (another service's token), and
 *     optionally person (a member's token), without which the manifest check is skipped, since a manifest takes a
 *     person's token;
 *   principal: a person or agent account with at least one group in that tenant;
 *   ref: a record reference that belongs to at least one group.
 */
import { readFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";

type Json = any;
export type Config = {
	module: string;
	tenant: string;
	tokens: { reader: string; not_reader: string; person?: string };
	principal: string;
	ref: string;
};

class Failure extends Error {}
const must = (ok: unknown, message: string) => {
	if (!ok) throw new Failure(message);
};

async function get(base: string, path: string, token?: string): Promise<{ status: number; body: Json }> {
	const res = await fetch(base + path, { headers: token ? { Authorization: `Bearer ${token}` } : {} });
	const text = await res.text();
	let body: Json = null;
	try {
		body = JSON.parse(text);
	} catch {}
	return { status: res.status, body };
}

const ROLES = new Set(["owner", "member"]);
const REF = /^[a-z0-9_-]+:[a-z0-9_]+:[^:\s]+$/;

function checkGroups(body: Json, moduleID: string, withRole: boolean, what: string) {
	must(body && Array.isArray(body.groups), `${what}: the answer has no groups array`);
	for (const g of body.groups) {
		must(typeof g.ref === "string" && REF.test(g.ref), `${what}: ${JSON.stringify(g.ref)} isn't a reference`);
		must(g.ref.startsWith(moduleID + ":"), `${what}: ${g.ref} isn't one of the module's own groups`);
		must(typeof g.name === "string", `${what}: ${g.ref} has no name`);
		if (withRole) must(ROLES.has(g.role), `${what}: ${g.ref} has role ${JSON.stringify(g.role)}`);
	}
}

/** run checks one module and returns the failures, empty when it passes. */
export async function run(base: string, cfg: Config): Promise<string[]> {
	const failures: string[] = [];
	const check = async (name: string, fn: () => Promise<void>) => {
		try {
			await fn();
		} catch (e) {
			failures.push(`${name}: ${e instanceof Error ? e.message : String(e)}`);
		}
	};
	const moduleID = cfg.module;
	const members = `/internal/v1/groups/members/${encodeURIComponent(cfg.principal)}?tenant=${encodeURIComponent(cfg.tenant)}`;
	const of = `/internal/v1/groups/of?tenant=${encodeURIComponent(cfg.tenant)}&ref=${encodeURIComponent(cfg.ref)}`;
	const unknown = `/internal/v1/groups/of?tenant=${encodeURIComponent(cfg.tenant)}&ref=${encodeURIComponent(`${moduleID}:nothing:none_0`)}`;

	if (cfg.tokens.person) {
		await check("the manifest lists groups", async () => {
			const manifest = await get(base, "/v1/module", cfg.tokens.person);
			must(manifest.status === 200 && Array.isArray(manifest.body?.features), `manifest answered ${manifest.status}`);
			must(manifest.body.id === moduleID, `manifest id is ${JSON.stringify(manifest.body.id)}`);
			must(manifest.body.features.includes("groups"), "features has no groups");
		});
	}
	await check("a reader gets a principal's groups", async () => {
		const r = await get(base, members, cfg.tokens.reader);
		must(r.status === 200, `answered ${r.status}`);
		checkGroups(r.body, moduleID, true, "members");
		must(r.body.groups.length > 0, "the principal has no groups");
	});
	await check("a reader gets a record's groups", async () => {
		const r = await get(base, of, cfg.tokens.reader);
		must(r.status === 200, `answered ${r.status}`);
		checkGroups(r.body, moduleID, false, "of");
		must(r.body.groups.length > 0, "the record has no groups");
	});
	await check("an unknown record has none", async () => {
		const r = await get(base, unknown, cfg.tokens.reader);
		must(r.status === 200 && Array.isArray(r.body?.groups) && r.body.groups.length === 0, `answered ${r.status} ${JSON.stringify(r.body)}`);
	});
	for (const [name, token] of [
		["another service", cfg.tokens.not_reader],
		["no token", undefined],
	] as const) {
		await check(`${name} is refused`, async () => {
			for (const path of [members, of]) {
				const r = await get(base, path, token);
				must(r.status === 403 || r.status === 401, `${path} answered ${r.status}`);
				must(!Array.isArray(r.body?.groups), `${path} answered groups`);
			}
		});
	}
	return failures;
}

type Break = "none" | "open" | "forged" | "no_role" | "unknown_fails" | "no_feature";

function stub(broken: Break): Promise<Server> {
	const server = createServer((req, res) => {
		const url = new URL(req.url ?? "/", "http://stub");
		const send = (status: number, body: Json) => {
			res.writeHead(status, { "Content-Type": "application/json" });
			res.end(JSON.stringify(body));
		};
		if (url.pathname === "/v1/module") {
			if (req.headers.authorization !== "Bearer person") return send(401, { error: "unauthorized" });
			return send(200, { id: "collab", api_version: 1, features: broken === "no_feature" ? ["ontology"] : ["ontology", "groups"] });
		}
		const auth = req.headers.authorization ?? "";
		if (broken !== "open" && auth !== "Bearer reader") return send(auth ? 403 : 401, { error: "forbidden" });
		if (url.pathname === "/internal/v1/groups/members/usr_dan") {
			const groups = [{ ref: "collab:work_group:wg_1", name: "Platform", role: broken === "no_role" ? "boss" : "owner" }];
			if (broken === "forged") groups.push({ ref: "other:work_group:wg_9", name: "Forged", role: "member" });
			return send(200, { groups });
		}
		if (url.pathname === "/internal/v1/groups/of") {
			if (url.searchParams.get("ref") === "collab:work_item:wi_1") return send(200, { groups: [{ ref: "collab:work_group:wg_1", name: "Platform" }] });
			return broken === "unknown_fails" ? send(404, { error: "not_found" }) : send(200, { groups: [] });
		}
		send(404, { error: "not_found" });
	});
	return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve(server)));
}

async function selfTest(): Promise<boolean> {
	const cfg: Config = { module: "collab", tenant: "ten_acme", tokens: { reader: "reader", not_reader: "other", person: "person" }, principal: "usr_dan", ref: "collab:work_item:wi_1" };
	let ok = true;
	for (const broken of ["none", "open", "forged", "no_role", "unknown_fails", "no_feature"] as Break[]) {
		const server = await stub(broken);
		const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
		const failures = await run(base, cfg);
		server.close();
		const passed = failures.length === 0;
		if (passed !== (broken === "none")) {
			ok = false;
			console.error(`stub ${broken}: ${passed ? "passed but should fail" : failures.join("; ")}`);
		} else {
			console.log(`ok    stub ${broken}${passed ? "" : ` fails: ${failures[0]}`}`);
		}
	}
	return ok;
}

const [arg1, arg2] = process.argv.slice(2);
if (arg1 === "--self-test") {
	process.exit((await selfTest()) ? 0 : 1);
} else if (arg1 && arg2) {
	const failures = await run(arg1.replace(/\/$/, ""), JSON.parse(readFileSync(arg2, "utf8")));
	for (const f of failures) console.error(`FAIL  ${f}`);
	console.log(failures.length ? `${failures.length} failed` : "groups: all checks passed");
	process.exit(failures.length ? 1 : 0);
} else if (arg1 !== undefined) {
	console.error("usage: groups-conformance.ts <module URL> <config.json> | --self-test");
	process.exit(2);
}
