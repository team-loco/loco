import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ResourceService, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { discard, field, renderResource, settingsFixture } from "./settings-fixture";

test("renaming waits for names and rejects a case-insensitive duplicate without sending an update", async () => {
	const fixture = settingsFixture();
	const names = fixture.api.hold<{ resources: Resource[] }>();
	fixture.api.on(ResourceService, { listWorkspaceResources: async () => await names.response });
	await renderResource(fixture);
	const name = field("Name");
	await expect.element(name).toHaveValue("Public Shop");
	await name.fill("TAKEN NAME");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	names.release({ resources: [{ ...fixture.state.resource, id: "res-taken", name: "Taken Name" }] });
	await expect.element(save).toBeEnabled();
	await save.click();
	await expect.element(page.getByText("TAKEN NAME already exists in this workspace", { exact: true })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("a name clash is found by asking the server for the typed name, whatever the workspace size", async () => {
	const fixture = settingsFixture();
	const taken = { ...fixture.state.resource, id: "res-taken", name: "Taken Name", slug: "taken-name" };
	fixture.api.on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: request.query !== "" && taken.name.toLowerCase().includes(request.query.toLowerCase()) ? [taken] : [],
		}),
	});
	await renderResource(fixture);
	await field("Name").fill("taken name");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeEnabled();
	await save.click();
	await expect.element(page.getByText("taken name already exists in this workspace", { exact: true })).toBeVisible();
	const queries = fixture.api.requests(ResourceService, "listWorkspaceResources").map((request) => request.query);
	expect(queries).not.toContain("");
	expect(queries).toContain("taken name");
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
	await renderResource(fixture);
	const section = page.getByRole("region", { name: "Deployment behavior", exact: true });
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
