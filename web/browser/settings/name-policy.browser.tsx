import { create, equals } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ResourceService, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { DeploymentService, FailurePolicySchema, RestartPolicy } from "@gen/loco/deployment/v1/deployment_pb";
import { discard, field, renderResource, settingsFixture } from "./settings-fixture";

test("renaming waits for the name lookup and rejects a case-insensitive duplicate without sending an update", async () => {
	const fixture = settingsFixture();
	const lookup = fixture.api.hold<{ resource: Resource }>();
	fixture.api.on(ResourceService, {
		getResource: async (request) => {
			if (request.key.case !== "slugKey") return { resource: fixture.state.resource };
			if (request.key.value.slug === "taken-name") return await lookup.response;
			throw new ConnectError("resource not found", Code.NotFound);
		},
	});
	await renderResource(fixture, { group: "general" });
	const name = field("Name");
	await expect.element(name).toHaveValue("Public Shop");
	await name.fill("TAKEN NAME");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	lookup.release({ resource: { ...fixture.state.resource, id: "res-taken", name: "Taken Name", slug: "taken-name" } });
	await expect.element(save).toBeEnabled();
	await save.click();
	await expect.element(page.getByText("TAKEN NAME already exists in this workspace", { exact: true })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("a name is checked by looking up its slug, never by listing the workspace", async () => {
	const fixture = settingsFixture();
	await renderResource(fixture, { group: "general" });
	await field("Name").fill("Fresh Name");
	await expect
		.poll(() =>
			fixture.api
				.requests(ResourceService, "getResource")
				.some((request) => request.key.case === "slugKey" && request.key.value.slug === "fresh-name"),
		)
		.toBe(true);
	expect(
		fixture.api.requests(ResourceService, "listWorkspaceResources").filter((r) => r.pageSize === 200),
	).toHaveLength(0);
});

test("a failed name lookup blocks saving and says so", async () => {
	const fixture = settingsFixture();
	fixture.api.on(ResourceService, {
		getResource: (request) => {
			if (request.key.case === "slugKey") throw new ConnectError("down", Code.Unavailable);
			return { resource: fixture.state.resource };
		},
	});
	await renderResource(fixture, { group: "general" });
	await field("Name").fill("Another Name");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("deployment policy validates seconds, reports server bounds and changes without a deployment", async () => {
	const fixture = settingsFixture();
	let reject = true;
	fixture.api.on(ResourceService, {
		updateResource: (request) => {
			if (reject) throw new ConnectError("must be between 1 and 5", Code.InvalidArgument);
			const configuration = fixture.state.resource.environments[0];
			if (configuration === undefined) throw new Error("Missing configuration");
			configuration.failurePolicy = request.failurePolicy;
			return {};
		},
	});
	await renderResource(fixture, { group: "rollout" });
	const section = page.getByRole("region", { name: "Restarts and timeout", exact: true });
	await expect.element(section.getByRole("switch")).not.toBeInTheDocument();
	const timeout = field("Deploy timeout");
	const limit = field("Restart limit");
	await expect.element(limit).toHaveValue("5");
	await expect.element(timeout).toHaveValue("300");
	await timeout.fill("0");
	await expect.element(page.getByText("Whole seconds, at least 1", { exact: true })).toBeVisible();
	await expect.element(timeout).toHaveAttribute("aria-invalid", "true");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await save.click();
	await expect.element(save).toBeDisabled();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
	await timeout.fill("600");
	await limit.fill("6");
	await save.click();
	await expect.element(section).toMatchTextContent("Must be between 1 and 5.");
	reject = false;
	await limit.fill("3");
	await save.click();
	await expect.element(discard()).not.toBeInTheDocument();
	await expect.element(page.getByText("No redeploy needed.", { exact: false })).toBeVisible();
	await section.getByRole("button", { name: "Never", exact: true }).click();
	await expect.element(limit).not.toBeInTheDocument();
	await expect.element(section).toMatchTextContent("A replica that exits stops a new version");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await save.click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	expect(fixture.api.requests(ResourceService, "updateResource")[1]).toMatchObject({
		resourceId: "res-1",
		environmentId: "env-1",
		failurePolicy: { maxRestarts: 3, deployTimeoutSeconds: 600 },
	});
});

test("a failure policy someone else saves first stays, and the edit waits for another save", async () => {
	const fixture = settingsFixture();
	const configuration = fixture.state.resource.environments[0]!;
	const theirs = create(FailurePolicySchema, { restartPolicy: RestartPolicy.ALWAYS, deployTimeoutSeconds: 300 });
	let raced = false;
	fixture.api.on(ResourceService, {
		updateResource: ({ failurePolicy, baseFailurePolicy }) => {
			// Their save lands while this page's first request is on its way.
			if (!raced) {
				configuration.failurePolicy = theirs;
				configuration.revision += 1n;
			}
			raced = true;
			if (
				baseFailurePolicy !== undefined &&
				!equals(FailurePolicySchema, baseFailurePolicy, configuration.failurePolicy!)
			)
				throw new ConnectError("the failure policy changed since it was loaded", Code.FailedPrecondition);
			configuration.failurePolicy = failurePolicy;
			return {};
		},
	});
	await renderResource(fixture, { group: "rollout" });
	await field("Deploy timeout").fill("600");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await save.click();
	await expect.element(page.getByText("Public Shop changed since you opened it", { exact: true })).toBeVisible();
	expect(configuration.failurePolicy).toEqual(theirs);
	await expect
		.element(page.getByRole("button", { name: "Always", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await expect.element(field("Deploy timeout")).toHaveValue("600");
	await save.click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(configuration.failurePolicy).toMatchObject({
		restartPolicy: RestartPolicy.ALWAYS,
		deployTimeoutSeconds: 600,
	});
});
