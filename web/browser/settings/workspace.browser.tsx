import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { base, orgId, renderShell, shellApi, workspaceId } from "../shell/controls-fixture";

test("renaming a workspace sends only the name, and a description edit only the description", async () => {
	const workspace = { id: workspaceId, orgId, name: "shared", description: "Shop" };
	const api = shellApi().on(WorkspaceService, {
		getWorkspace: () => ({ workspace }),
		updateWorkspace: ({ name, description }) => {
			workspace.name = name ?? workspace.name;
			workspace.description = description ?? workspace.description;
			return {};
		},
	});
	await renderShell(`${base}/settings?scope=workspace`, api);
	const name = page.getByPlaceholder("storefront", { exact: true });
	const description = page.getByPlaceholder("What runs in this workspace", { exact: true });
	const save = page.getByRole("button", { name: "Save", exact: true });
	// A field changed back is no edit.
	await description.fill("Shops");
	await description.fill("Shop");
	await expect.element(save).not.toBeInTheDocument();
	await name.fill("store");
	// Someone else saves a description while this form is open.
	workspace.description = "The online shop";
	await save.click();
	await expect.element(description).toHaveValue("The online shop");
	await expect.element(name).toHaveValue("store");
	await description.fill("Everything we sell");
	await save.click();
	await expect.element(save).not.toBeInTheDocument();
	expect(workspace).toMatchObject({ name: "store", description: "Everything we sell" });
	const sent = api.requests(WorkspaceService, "updateWorkspace");
	expect(sent.map((request) => [request.name, request.description])).toEqual([
		["store", undefined],
		[undefined, "Everything we sell"],
	]);
});
