import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { renderSettings, settingsFixture } from "./settings-fixture";

test("making a public resource internal requires confirmation and cancellation keeps the edit", async () => {
	const { api } = await renderSettings(settingsFixture({ publicAccess: true }));
	const toggle = page.getByRole("switch", { name: "Public", exact: true });
	await expect.element(toggle).toBeChecked();
	await toggle.click();
	const save = page.getByRole("button", { name: "Save & redeploy", exact: true });
	await save.click();
	const dialog = page.getByRole("alertdialog", { name: "Make Public Shop internal?" });
	await expect.element(dialog).toMatchTextContent("web.apps.example.test");
	expect(api.requests(DomainService, "deleteResourceDomain")).toHaveLength(0);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(api.requests(DomainService, "deleteResourceDomain")).toHaveLength(0);
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await expect.element(toggle).not.toBeChecked();
	await save.click();
	await dialog.getByRole("button", { name: "Remove domain and save", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Discard", exact: true })).not.toBeInTheDocument();
	expect(api.requests(DomainService, "deleteResourceDomain")).toMatchObject([{ domainId: "dom-1" }]);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
});
