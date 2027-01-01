import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { base, environmentId, renderShell, resources, shellApi, workspaceId } from "../shell/controls-fixture";

test("workspace settings say when the environments could not load, and Retry loads them", async () => {
	let down = true;
	const api = shellApi().on(EnvironmentService, {
		listEnvironments: () => {
			if (down) throw new ConnectError("down", Code.Unavailable);
			return { environments: [{ id: environmentId, workspaceId, name: "production", slug: "production" }] };
		},
	});
	await renderShell(`${base}/settings?scope=workspace`, api);
	const section = page.getByRole("region", { name: "Environments", exact: true });
	await expect.element(section.getByRole("alert")).toMatchTextContent("Couldn’t load environments");
	await expect.element(section.getByText("No environments yet.")).not.toBeInTheDocument();
	down = false;
	await section.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(section.getByRole("table", { name: "Environments", exact: true })).toBeVisible();
	await expect.element(section.getByRole("alert")).not.toBeInTheDocument();
});

test("settings of someone with access to single resources say when those could not load", async () => {
	const api = shellApi()
		.on(TokenService, {
			getScopes: () => ({
				scopes: [{ scope: Scope.READ, entityType: EntityType.RESOURCE, entityId: resources[0]!.id }],
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => {
				throw new ConnectError("down", Code.Unavailable);
			},
		});
	await renderShell(`${base}/settings?scope=workspace`, api);
	await expect.element(page.getByRole("heading", { name: "Couldn’t load resources" })).toBeVisible();
});
