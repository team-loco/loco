import { create } from "@bufbuild/protobuf";
import { textOf } from "@/lib/node-text";
import { describe, expect, test } from "bun:test";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { SecretSchema, SecretUserSchema } from "@gen/loco/secret/v1/secret_pb";

import { deleteBlocked, importPreview, matchesSearch, secretHint, secretNameProblem } from "./secrets";

describe("secretNameProblem", () => {
	test("accepts letters of either case and refuses a bad or taken name", () => {
		expect(secretNameProblem("", false, "production")).toBe("");
		expect(secretNameProblem("db_url", false, "production")).toBe("");
		expect(textOf(secretNameProblem("1KEY", false, "production"))).toBe(
			"Use letters, digits and underscores, not starting with a digit.",
		);
		expect(textOf(secretNameProblem("API_KEY", true, "production"))).toBe("API_KEY already exists in production.");
		expect(secretNameProblem("API_KEY", false, "production")).toBe("");
	});
});

describe("secretHint", () => {
	const api = create(SecretUserSchema, {
		resourceSlug: "api",
		resourceType: ResourceType.SERVICE,
	});
	const web = create(SecretUserSchema, {
		resourceSlug: "web",
		resourceType: ResourceType.SERVICE,
	});
	const cron = create(SecretUserSchema, {
		resourceSlug: "nightly-backup",
		resourceType: ResourceType.CRON,
	});
	const secondCron = create(SecretUserSchema, {
		resourceSlug: "cleanup",
		resourceType: ResourceType.CRON,
	});
	test("shows the reference for a new secret and who gets an updated value", () => {
		expect(textOf(secretHint("", [], false))).toBe("Refer to it from a resource’s variables as ${{ secrets.NAME }}.");
		expect(textOf(secretHint("API_KEY", [], true))).toBe("No resource refers to it yet.");
		expect(textOf(secretHint("API_KEY", [api], true))).toBe("api gets the new value on its next deploy or restart.");
		expect(textOf(secretHint("API_KEY", [api, web], true))).toBe(
			"api and web get the new value on their next deploy or restart.",
		);
	});
	test("keeps service guidance when the resource type is unspecified", () => {
		const user = create(SecretUserSchema, { resourceSlug: "api" });
		expect(textOf(secretHint("API_KEY", [user], true))).toBe("api gets the new value on its next deploy or restart.");
	});
	test("explains cron-only updates", () => {
		expect(textOf(secretHint("API_KEY", [cron], true))).toBe(
			"nightly-backup gets the new value on its next run after a deploy, settings change, Run now, pause or resume.",
		);
		expect(textOf(secretHint("API_KEY", [cron, secondCron], true))).toBe(
			"nightly-backup and cleanup get the new value on their next run after a deploy, settings change, Run now, pause or resume.",
		);
	});
	test("names services and cron jobs with their applicable actions", () => {
		expect(textOf(secretHint("API_KEY", [api, cron], true))).toBe(
			"api gets the new value on its next deploy or restart. nightly-backup gets the new value on its next run after a deploy, settings change, Run now, pause or resume.",
		);
	});
});

describe("deleteBlocked", () => {
	test("names the resources that keep a secret from being deleted", () => {
		expect(textOf(deleteBlocked(["api", "web"]))).toBe("Read by api and web. Remove the reference and redeploy first.");
	});
});

describe("importPreview", () => {
	test("counts the names found and those that replace a secret", () => {
		const preview = importPreview("# comment\nexport API_KEY=a\nNEW=b\n", new Set(["API_KEY"]));
		expect(preview.values).toEqual({ API_KEY: "a", NEW: "b" });
		expect(preview.summary).toBe("2 found, 1 replace existing");
		expect(importPreview("", new Set()).summary).toBe("Nothing found yet");
		expect(importPreview("db_url=1", new Set()).values).toEqual({ db_url: "1" });
	});

	test("notes the skipped lines, repeated names and replaced secrets", () => {
		const preview = importPreview("A=1\noops\nA=2\nB=3", new Set(["B"]));
		expect(preview.values).toEqual({ A: "2", B: "3" });
		expect(preview.notes).toEqual([
			"Skipped line 2 (not KEY=value).",
			"A appears more than once; the last value is used.",
			"Replaces B.",
		]);
	});
});

describe("matchesSearch", () => {
	test("matches the name or a resource that uses the secret", () => {
		const secret = create(SecretSchema, { name: "DATABASE_URL", usedBy: [{ resourceSlug: "worker" }] });
		expect(matchesSearch(secret, "database")).toBe(true);
		expect(matchesSearch(secret, "work")).toBe(true);
		expect(matchesSearch(secret, "web")).toBe(false);
	});
});
