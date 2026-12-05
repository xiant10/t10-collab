/**
 * Checks an ontology descriptor: against descriptor.schema.json, then against the contract's rules that cross-reference
 * parts of a descriptor, which a schema can't hold. The conformance suite and t10-template's checks use it too.
 *
 *   node contracts/ontology/descriptor.ts file.json...   # check descriptors; exits 1 on any error
 *   node contracts/ontology/descriptor.ts --self-test    # the examples in testdata/ give the expected results
 *
 * It needs nothing beyond Node: the schema validator covers the keywords the schema uses.
 */
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const here = fileURLToPath(new URL(".", import.meta.url));
type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
type Obj = { [key: string]: Json };
const isObj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const obj = (v: unknown): Obj => (isObj(v) ? v : {});

export const schema = JSON.parse(readFileSync(join(here, "descriptor.schema.json"), "utf8")) as Obj;
export const interfaces = JSON.parse(readFileSync(join(here, "interfaces.json"), "utf8")) as Record<string, { properties: Record<string, Obj> }>;

// The JSON Schema keywords descriptor.schema.json uses.
function typeOf(v: unknown): string {
	if (v === null) return "null";
	if (Array.isArray(v)) return "array";
	if (typeof v === "number") return Number.isInteger(v) ? "integer" : "number";
	return typeof v;
}
function resolve(s: Obj): Obj {
	const ref = s.$ref;
	if (typeof ref !== "string") return s;
	const name = ref.replace("#/$defs/", "");
	return resolve(obj(obj(schema.$defs)[name]));
}
function validate(value: unknown, raw: Obj, path: string, errors: string[]): void {
	const s = resolve(raw);
	const fail = (msg: string) => errors.push(`${path || "/"}: ${msg}`);
	if (typeof s.type === "string") {
		const t = typeOf(value);
		if (!(t === s.type || (s.type === "number" && t === "integer"))) return fail(`is ${t}, not ${s.type}`);
	}
	if (Array.isArray(s.enum) && !s.enum.includes(value as Json)) return fail(`is not one of ${s.enum.join(", ")}`);
	if ("const" in s && s.const !== value) return fail(`is not ${JSON.stringify(s.const)}`);
	if (typeof value === "string") {
		if (typeof s.pattern === "string" && !new RegExp(s.pattern, "u").test(value)) fail(`"${value}" doesn't match ${s.pattern}`);
		if (typeof s.minLength === "number" && [...value].length < s.minLength) fail("is too short");
		if (typeof s.maxLength === "number" && [...value].length > s.maxLength) fail("is too long");
	}
	if (typeof value === "number" && typeof s.minimum === "number" && value < s.minimum) fail(`is below ${s.minimum}`);
	if (Array.isArray(value) && isObj(s.items)) value.forEach((item, i) => validate(item, s.items as Obj, `${path}/${i}`, errors));
	if (isObj(value)) {
		for (const key of (s.required as string[] | undefined) ?? []) if (!(key in value)) fail(`needs ${key}`);
		const props = obj(s.properties);
		for (const [key, item] of Object.entries(value)) {
			if (isObj(s.propertyNames)) validate(key, s.propertyNames, `${path}/${key} (name)`, errors);
			if (key in props) validate(item, obj(props[key]), `${path}/${key}`, errors);
			else if (s.additionalProperties === false) fail(`has unknown ${key}`);
			else if (isObj(s.additionalProperties)) validate(item, s.additionalProperties, `${path}/${key}`, errors);
		}
	}
	for (const sub of (s.allOf as Obj[] | undefined) ?? []) validate(value, sub, path, errors);
	if (Array.isArray(s.anyOf)) {
		const fits = (s.anyOf as Obj[]).some((sub) => {
			const inner: string[] = [];
			validate(value, sub, path, inner);
			return inner.length === 0;
		});
		if (!fits) fail("fits none of its forms");
	}
	if (isObj(s.not)) {
		const inner: string[] = [];
		validate(value, s.not, path, inner);
		if (inner.length === 0) fail("has what it mustn't");
	}
	if (isObj(s.if)) {
		const inner: string[] = [];
		validate(value, s.if, path, inner);
		const branch = inner.length === 0 ? s.then : s.else;
		if (isObj(branch)) validate(value, branch, path, errors);
	}
}

/** Every problem with a descriptor, empty when it meets the contract. */
export function checkDescriptor(d: unknown): string[] {
	const errors: string[] = [];
	validate(d, schema, "", errors);
	if (errors.length > 0 || !isObj(d)) return errors;
	const err = (msg: string) => errors.push(msg);
	const module = d.module as string;
	const types = obj(d.object_types);
	const actions = obj(d.action_types);
	const local = (to: string) => to.split(":")[0] === module;
	const declared = (to: string) => !local(to) || to.split(":")[1] in types;

	const used = new Set<string>();
	for (const [name, rawType] of Object.entries(types)) {
		const t = obj(rawType);
		const props = obj(t.properties);
		if (!(String(t.title) in props)) err(`${name}: its title ${t.title} isn't one of its properties`);
		for (const iface of t.implements as string[]) {
			used.add(iface);
			const def = interfaces[iface];
			if (def === undefined) {
				err(`${name}: ${iface} isn't an interface the contract defines`);
				continue;
			}
			for (const [prop, want] of Object.entries(def.properties)) {
				const have = obj(props[prop]);
				if (have.type !== want.type || (want.to !== undefined && have.to !== want.to)) {
					err(`${name}: ${iface} needs ${prop} as ${want.type}${want.to ? ` to ${want.to}` : ""}`);
				}
			}
		}
		for (const [prop, rawProp] of Object.entries(props)) {
			const p = obj(rawProp);
			if (typeof p.to === "string" && !declared(p.to)) err(`${name}.${prop}: ${p.to} isn't a declared type`);
			if (p.variant !== undefined) err(`${name}.${prop}: only a tenant property names a variant`);
		}
		for (const prop of (t.text_search as string[] | undefined) ?? []) {
			const p = obj(props[prop]);
			if (!(prop in props) || (p.type !== "string" && p.type !== "text") || p.sensitivity !== undefined) {
				err(`${name}.text_search: ${prop} isn't one of its string or text properties without a sensitivity`);
			}
		}
		const ops = (t.filter_ops as string[] | undefined) ?? [];
		for (const base of ["eq", "in", "lt", "gt", "contains", "and"]) {
			if (!ops.includes(base)) err(`${name}.filter_ops: leaves out ${base}, which every search takes`);
		}
		if (t.count_by === true && !ops.includes("exists")) err(`${name}.count_by: counting values needs exists in filter_ops, which counts those with none`);
		for (const [search, rawSearch] of Object.entries(obj(t.searches))) {
			const body = obj(obj(rawSearch).body);
			const where = `${name}.searches.${search}`;
			checkSearchFilter(where, body.filter, props, ops, err);
			if (body.count_by !== undefined) {
				const p = obj(props[String(body.count_by)]);
				if (t.count_by !== true) err(`${where}: counts by value on a type without count_by`);
				else if ((p.type !== "enum" && p.type !== "boolean") || p.sensitivity !== undefined) err(`${where}: count_by ${body.count_by} isn't one of its enum or boolean properties without a sensitivity`);
			}
			if (body.limit === 0 && body.count_by === undefined) err(`${where}: limit 0 goes with count_by`);
		}
		if (t.variant_by !== undefined && obj(props[String(t.variant_by)]).type !== "enum") {
			err(`${name}.variant_by: ${t.variant_by} isn't one of its enum properties`);
		}
		const variants = (obj(props[String(t.variant_by)]).values as string[] | undefined) ?? [];
		for (const [prop, list] of Object.entries(obj(t.transitions))) {
			const seen = new Set<string>();
			for (const raw of list as Json[]) {
				checkTransition(name, prop, obj(raw), t, (obj(props[prop]).values as string[] | undefined) ?? [], variants, (_v, values) => values, err);
				const key = `${obj(raw).variant ?? ""}\u0000${obj(raw).id}`;
				if (seen.has(key)) err(`${name}.transitions.${prop}: ${obj(raw).id} is declared twice`);
				seen.add(key);
			}
		}
		for (const [link, rawLink] of Object.entries(obj(t.links))) {
			const l = obj(rawLink);
			if (!declared(String(l.to))) err(`${name}.links.${link}: ${l.to} isn't a declared type`);
		}
	}
	const listed = new Set(d.interfaces as string[]);
	for (const iface of used) if (!listed.has(iface)) err(`interfaces: leaves out ${iface}, which a type implements`);
	for (const iface of listed) if (!used.has(iface)) err(`interfaces: lists ${iface}, which no type implements`);

	for (const [name, rawAction] of Object.entries(actions)) {
		const a = obj(rawAction);
		if (a.on !== undefined && !(String(a.on) in types)) {
			err(`${name}: acts on ${a.on}, which isn't a declared type`);
			continue;
		}
		const props = obj(obj(types[String(a.on)]).properties);
		if (a.when !== undefined) checkWhen(name, a, props, err);
		const picks = Object.entries(obj(a.params)).filter(([, p]) => obj(p).transition !== undefined);
		if (picks.length > 1) err(`${name}: has ${picks.length} parameters that pick a transition; an action has at most one`);
		for (const [param, raw] of picks) {
			const p = obj(raw);
			const tp = obj(props[String(p.transition)]);
			if (a.on === undefined) err(`${name}.${param}: picks a transition, but the action creates an object`);
			else if (p.type !== "enum") err(`${name}.${param}: picks a transition, so it's an enum`);
			else if (!(String(p.transition) in props) || tp.type !== "enum" || tp.sensitivity !== undefined) err(`${name}.${param}: ${p.transition} isn't one of ${a.on}'s core enum properties without a sensitivity`);
			if (p.label === true) err(`${name}.${param}: picks a transition, so it isn't "label": true`);
			if (p.values !== undefined) err(`${name}.${param}: picks a transition, so its values are the transitions' IDs, not declared ones`);
		}
		for (const [param, rawParam] of Object.entries(obj(a.params))) {
			const p = obj(rawParam);
			if (obj(props[param]).derived === true) err(`${name}: param ${param} would set the derived ${a.on}.${param}`);
			if (typeof p.to === "string" && !declared(p.to)) err(`${name}.${param}: ${p.to} isn't a declared type`);
		}
	}
	for (const name of d.restricted as string[]) {
		if (!(name in actions)) err(`restricted: ${name} isn't a declared action`);
		else if (obj(actions[name]).agent !== "never") err(`restricted: ${name} has tier ${obj(actions[name]).agent}, not never`);
	}
	for (const [kind, rawEvent] of Object.entries(obj(d.events))) {
		if (!(String(obj(rawEvent).on) in types)) err(`events.${kind}: ${obj(rawEvent).on} isn't a declared type`);
	}
	errors.push(...checkTenant(d));
	return errors;
}

/** An action's when: on a core enum property of its type with no sensitivity, with one non-empty list of its core values. */
function checkWhen(name: string, a: Obj, props: Obj, err: (msg: string) => void): void {
	const w = obj(a.when);
	if (a.on === undefined) return err(`${name}.when: an action that creates an object declares no when`);
	const p = obj(props[String(w.property)]);
	if (!(String(w.property) in props) || p.type !== "enum") return err(`${name}.when: ${w.property} isn't one of ${a.on}'s core enum properties`);
	if (p.sensitivity !== undefined) err(`${name}.when: ${a.on}.${w.property} is sensitive`);
	const inList = (w.in as string[] | undefined) ?? [];
	const notIn = (w.not_in as string[] | undefined) ?? [];
	if ((inList.length > 0) === (notIn.length > 0)) err(`${name}.when: gives exactly one of in and not_in, with at least one value`);
	const values = (p.values as string[] | undefined) ?? [];
	for (const v of [...inList, ...notIn]) if (!values.includes(v)) err(`${name}.when: ${v} isn't one of ${a.on}.${w.property}'s values`);
}

/** A transition: a core enum property with no sensitivity, a non-empty from and a to among its variant's values, agent never or nothing. */
function checkTransition(typeName: string, prop: string, tr: Obj, t: Obj, values: string[], variants: string[], ofVariant: (variant: string, values: string[]) => string[], err: (msg: string) => void): void {
	const where = `${typeName}.transitions.${prop}`;
	const p = obj(obj(t.properties)[prop]);
	if (p.type !== "enum") return err(`${where}: ${prop} isn't one of ${typeName}'s core enum properties`);
	if (p.sensitivity !== undefined) return err(`${where}: ${typeName}.${prop} is sensitive`);
	if (tr.variant !== undefined) {
		if (t.variant_by === undefined) err(`${where}: ${tr.id} names a variant, but ${typeName} has no variant_by`);
		else if (!variants.includes(String(tr.variant))) err(`${where}: ${tr.id}'s variant ${tr.variant} isn't one of ${typeName}.${t.variant_by}'s values`);
		values = ofVariant(String(tr.variant), values);
	}
	const from = (tr.from as string[] | undefined) ?? [];
	if (from.length === 0) err(`${where}: ${tr.id} has no from`);
	for (const v of from) if (!values.includes(v)) err(`${where}: ${tr.id}'s from ${v} isn't one of its values`);
	if (!values.includes(String(tr.to))) err(`${where}: ${tr.id}'s to ${tr.to} isn't one of its values`);
}

/** A named search's filter: conditions on declared properties with no sensitivity, with operators the type takes. */
function checkSearchFilter(where: string, filter: unknown, props: Obj, ops: string[], err: (msg: string) => void, depth = 0): void {
	if (filter === undefined) return;
	const f = obj(filter);
	if (depth > 4) return err(`${where}: the filter nests too deep`);
	for (const group of ["and", "or"]) {
		if (f[group] === undefined) continue;
		if (!ops.includes(group)) err(`${where}: ${group}, which the type's filter_ops leaves out`);
		for (const sub of (f[group] as unknown[]) ?? []) checkSearchFilter(where, sub, props, ops, err, depth + 1);
		return;
	}
	const p = obj(props[String(f.property)]);
	if (!(String(f.property) in props)) err(`${where}: ${f.property} isn't one of its properties`);
	else if (p.sensitivity !== undefined) err(`${where}: ${f.property} is sensitive, which an agent can't filter on`);
	if (!ops.includes(String(f.op))) err(`${where}: ${f.op}, which the type's filter_ops leaves out`);
}

/** The tenant layer only adds: values to enums, and properties under new names. */
function checkTenant(d: Obj): string[] {
	const errors: string[] = [];
	const err = (msg: string) => errors.push(`tenant: ${msg}`);
	const tenant = obj(d.tenant);
	const types = obj(d.object_types);
	const actions = obj(d.action_types);
	const addValues = (where: string, values: Obj, core: Obj, added: Obj) => {
		for (const prop of Object.keys(values)) {
			const p = obj(core[prop] ?? added[prop]);
			if (!(prop in core) && !(prop in added)) err(`${where}.${prop}: adds values to a property that isn't declared`);
			else if (p.type !== "enum") err(`${where}.${prop}: adds values to a ${p.type}, not an enum`);
		}
	};
	const addProperties = (where: string, added: Obj, core: Obj) => {
		for (const prop of Object.keys(added)) if (prop in core) err(`${where}.${prop}: redeclares a core property`);
	};
	for (const [name, rawLayer] of Object.entries(obj(tenant.object_types))) {
		const layer = obj(rawLayer);
		if (!(name in types)) {
			err(`object_types.${name}: isn't a core type; a tenant layer adds no types`);
			continue;
		}
		const t = obj(types[name]);
		const coreProps = obj(t.properties);
		addProperties(name, obj(layer.properties), coreProps);
		for (const [prop, rawProp] of Object.entries(obj(layer.properties))) {
			if (obj(rawProp).variant !== undefined && t.variant_by === undefined) err(`${name}.${prop}: names a variant, but ${name} has no variant_by`);
		}
		addValues(name, obj(layer.values), coreProps, obj(layer.properties));
		const layerValues = obj(layer.values);
		const enumValues = (prop: string, p: Obj) => [...((p.values as string[] | undefined) ?? []), ...((layerValues[prop] as string[] | undefined) ?? [])];
		for (const [prop, rawEntries] of Object.entries(obj(layer.value_info))) {
			const p = obj(coreProps[prop] ?? obj(layer.properties)[prop]);
			if (p.type !== "enum") {
				err(`${name}.value_info.${prop}: isn't one of its enum properties`);
				continue;
			}
			const values = enumValues(prop, p);
			const variants = t.variant_by === undefined ? [] : enumValues(String(t.variant_by), obj(coreProps[String(t.variant_by)]));
			for (const rawEntry of rawEntries as Json[]) {
				const e = obj(rawEntry);
				if (!values.includes(String(e.value))) err(`${name}.value_info.${prop}: ${e.value} isn't one of its values`);
				if (e.variant === undefined) continue;
				if (t.variant_by === undefined) err(`${name}.value_info.${prop}: names a variant, but ${name} has no variant_by`);
				else if (!variants.includes(String(e.variant))) err(`${name}.value_info.${prop}: variant ${e.variant} isn't one of ${name}.${t.variant_by}'s values`);
			}
		}
		// A variant's values: those value_info names for it, and those it names for no variant.
		const info = obj(layer.value_info);
		const ofVariant = (prop: string) => (variant: string, values: string[]) => {
			const entries = ((info[prop] as Json[] | undefined) ?? []).map(obj);
			if (entries.length === 0) return values;
			return values.filter((v) => {
				const named = entries.filter((e) => e.value === v);
				return named.length === 0 || named.some((e) => e.variant === undefined || e.variant === variant);
			});
		};
		const variantValues = t.variant_by === undefined ? [] : enumValues(String(t.variant_by), obj(coreProps[String(t.variant_by)]));
		for (const [prop, list] of Object.entries(obj(layer.transitions))) {
			const seen = new Set<string>(((obj(t.transitions)[prop] as Json[] | undefined) ?? []).map((x) => `${obj(x).variant ?? ""}\u0000${obj(x).id}`));
			for (const raw of list as Json[]) {
				checkTransition(name, prop, obj(raw), t, enumValues(prop, obj(coreProps[prop])), variantValues, ofVariant(prop), err);
				const key = `${obj(raw).variant ?? ""}\u0000${obj(raw).id}`;
				if (seen.has(key)) err(`${name}.transitions.${prop}: ${obj(raw).id} is declared twice`);
				seen.add(key);
			}
		}
		for (const [link, rawLinkLayer] of Object.entries(obj(layer.links))) {
			const linkLayer = obj(rawLinkLayer);
			const coreLink = obj(obj(t.links)[link]);
			if (!(link in obj(t.links))) {
				err(`${name}.links.${link}: isn't a core link`);
				continue;
			}
			addProperties(`${name}.links.${link}`, obj(linkLayer.properties), obj(coreLink.properties));
			addValues(`${name}.links.${link}`, obj(linkLayer.values), obj(coreLink.properties), obj(linkLayer.properties));
		}
	}
	for (const [name, rawLayer] of Object.entries(obj(tenant.action_types))) {
		if (!(name in actions)) {
			err(`action_types.${name}: declares an action type; a tenant layer adds none`);
			continue;
		}
		const a = obj(actions[name]);
		const params = obj(a.params);
		for (const param of Object.keys(obj(obj(rawLayer).values))) {
			const p = obj(params[param]);
			if (!(param in params)) err(`${name}.${param}: adds values to a parameter that isn't declared`);
			else if (p.type !== "enum") err(`${name}.${param}: adds values to a ${p.type}, not an enum`);
			else if (p.transition !== undefined) err(`${name}.${param}: adds values to a parameter that picks a transition`);
			else if (p.label !== true && a.agent !== "never") err(`${name}.${param}: adds values to a parameter that isn't "label": true, on a ${a.agent} action`);
		}
	}
	return errors;
}

function selfTest(): number {
	const dir = join(here, "testdata");
	const expect = JSON.parse(readFileSync(join(dir, "invalid", "expect.json"), "utf8")) as Record<string, string>;
	let failed = 0;
	for (const file of readdirSync(join(dir, "valid")).filter((f) => f.endsWith(".json"))) {
		const errors = checkDescriptor(JSON.parse(readFileSync(join(dir, "valid", file), "utf8")));
		if (errors.length > 0) {
			failed++;
			console.error(`valid/${file} fails:\n  ${errors.join("\n  ")}`);
		}
	}
	const files = readdirSync(join(dir, "invalid")).filter((f) => f.endsWith(".json") && f !== "expect.json");
	for (const file of files) {
		const want = expect[file];
		const errors = checkDescriptor(JSON.parse(readFileSync(join(dir, "invalid", file), "utf8")));
		if (want === undefined) {
			failed++;
			console.error(`invalid/${file} has no expected error in expect.json`);
		} else if (!errors.some((e) => e.includes(want))) {
			failed++;
			console.error(`invalid/${file} should fail with "${want}", got:\n  ${errors.join("\n  ") || "(no errors)"}`);
		}
	}
	for (const file of Object.keys(expect)) if (!files.includes(file)) (failed++, console.error(`expect.json names missing ${file}`));
	console.log(failed === 0 ? "descriptor self-test passed" : `descriptor self-test: ${failed} failed`);
	return failed === 0 ? 0 : 1;
}

if (process.argv[1] !== undefined && fileURLToPath(import.meta.url) === process.argv[1]) {
	const args = process.argv.slice(2);
	if (args[0] === "--self-test") process.exit(selfTest());
	if (args.length === 0) {
		console.error("usage: descriptor.ts --self-test | file.json...");
		process.exit(2);
	}
	let bad = 0;
	for (const file of args) {
		const errors = checkDescriptor(JSON.parse(readFileSync(file, "utf8")));
		if (errors.length > 0) (bad++, console.error(`${file}:\n  ${errors.join("\n  ")}`));
	}
	process.exit(bad === 0 ? 0 : 1);
}
