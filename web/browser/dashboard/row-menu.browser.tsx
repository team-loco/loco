import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import {
	DeploymentPlacementSchema,
	DeploymentSchema,
	DeploymentService,
	DeploymentTrigger,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import {
	EnvironmentStatusSchema,
	RegionStatusSchema,
	ResourceSchema,
	ResourceStatus,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { Toaster } from "@/components/design/Sonner";
import { ThemeProvider } from "@/lib/theme-provider";
import { DashboardRowMenu } from "@/pages/dashboard/DashboardRowMenu";
import { envResource } from "@/pages/dashboard/useDashboardData";

import { FakeApi, renderApp } from "../fixture";

const environmentId = "env-production";
const workspaceId = "wks-1";

const running = create(DeploymentSchema, {
	id: "dep-running",
	resourceId: "res-svc-1",
	environmentId,
	placements: [create(DeploymentPlacementSchema, { region: "us-west", live: true, status: PlacementStatus.RUNNING })],
});

const resource = create(ResourceSchema, {
	id: "res-svc-1",
	workspaceId,
	slug: "svc-1",
	name: "svc-1",
	environmentStatuses: [
		create(EnvironmentStatusSchema, {
			environmentId,
			status: ResourceStatus.HEALTHY,
			regions: [
				create(RegionStatusSchema, {
					region: "us-west",
					status: ResourceStatus.HEALTHY,
					desiredReplicas: 1,
					readyReplicas: 1,
					deploymentId: running.id,
				}),
			],
		}),
	],
});

function RowMenu() {
	return (
		<>
			<DashboardRowMenu
				item={envResource(resource, [running], environmentId)}
				orgId="org-1"
				workspaceId={workspaceId}
				envName="production"
			/>
			<ThemeProvider>
				<Toaster />
			</ThemeProvider>
		</>
	);
}

async function renderRowMenu() {
	const api = new FakeApi()
		.on(TokenService, {
			getScopes: () => ({
				scopes: [{ scope: Scope.WRITE, entityType: EntityType.WORKSPACE, entityId: workspaceId }],
			}),
		})
		.on(DeploymentService, { createDeployment: () => ({}) });
	await renderApp(<RowMenu />, { api });
	return api;
}

async function chooseRestart() {
	await page.getByRole("button", { name: "Actions for svc-1" }).click();
	const restart = page.getByRole("menuitem", { name: /^Restart/ });
	await expect.element(restart).toBeEnabled();
	await restart.click();
	return page.getByRole("dialog", { name: "Restart svc-1" });
}

test("a cancelled restart sends nothing and reopening it at once restarts once", { repeats: 19 }, async () => {
	const api = await renderRowMenu();

	const first = await chooseRestart();
	await expect.element(first).toHaveTextContent("Picks up changed secrets.");
	await first.getByRole("button", { name: "Cancel" }).click();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);

	const second = await chooseRestart();
	await second.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(page.getByText("Redeploying", { exact: false })).toBeVisible();

	const sent = api.requests(DeploymentService, "createDeployment");
	expect(sent).toHaveLength(1);
	expect(sent[0]).toMatchObject({
		resourceId: "res-svc-1",
		environmentId,
		regions: ["us-west"],
		sourceDeploymentId: "dep-running",
		trigger: DeploymentTrigger.REDEPLOY,
	});
	expect(sent[0]?.spec).toBeUndefined();
	expect(sent[0]?.commit).toBeUndefined();
});
