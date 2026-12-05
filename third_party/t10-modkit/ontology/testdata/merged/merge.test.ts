/**
 * Holds web/ontology.ts's merge of a tenant layer into its core to the Go merge, which the agent's describe
 * answers: fixture.json is recorded by ontology's TestMergedFixture with ONTOLOGY_RECORD=1.
 *
 *   node --test ontology/testdata/merged/merge.test.ts
 */
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { paramsOf, propertiesOf, transitionsOf, type Descriptor } from "../../../web/ontology.ts";

const fixture = JSON.parse(readFileSync(new URL("fixture.json", import.meta.url), "utf8")) as {
	descriptor: Descriptor;
	types: Record<string, { properties: Record<string, unknown>; transitions: Record<string, unknown[]> }>;
	params: Record<string, Record<string, unknown>>;
};

test("properties merge as in Go", () => {
	for (const [type, want] of Object.entries(fixture.types)) {
		assert.deepEqual(propertiesOf(fixture.descriptor, type), want.properties, type);
	}
});

test("transitions merge as in Go", () => {
	for (const [type, want] of Object.entries(fixture.types)) {
		for (const [property, list] of Object.entries(want.transitions)) {
			assert.deepEqual(transitionsOf(fixture.descriptor, type, property), list, `${type}.${property}`);
		}
	}
});

test("parameters merge as in Go", () => {
	for (const [action, want] of Object.entries(fixture.params)) {
		assert.deepEqual(paramsOf(fixture.descriptor, action), want, action);
	}
});
