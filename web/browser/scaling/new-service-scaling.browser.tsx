import { NuqsAdapter } from "nuqs/adapters/react-router/v8";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { create } from "@bufbuild/protobuf";
import { EnvironmentSchema } from "@gen/loco/environment/v1/environment_pb";
import { RegionAvailability, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { draftsKey, type Draft } from "@/lib/drafts";
import { DraftSheet } from "@/pages/resources/NewService";

import { FakeApi, renderApp } from "../fixture";

const ORG = "org-1";
const WORKSPACE = "ws-1";
const REGION = "us-west";
const env = create(EnvironmentSchema, { id: "env-1", workspaceId: WORKSPACE, slug: "production", name: "Production" });

function fakeApi() {
	return new FakeApi()
		.on(TokenService, {
			getScopes: () => ({ scopes: [{ scope: Scope.WRITE, entityType: EntityType.WORKSPACE, entityId: WORKSPACE }] }),
		})
		.on(ConfigService, {
			getConfig: () => ({
				defaultRegion: REGION,
				serviceDefaults: { cpu: "0.25", memory: "256Mi", minReplicas: 1, maxReplicas: 1, cpuTarget: 70 },
				sizeLimits: {
					minCpuMillis: 100,
					maxCpuMillis: 4000,
					minMemoryBytes: 128n * 1024n * 1024n,
					maxMemoryBytes: 8192n * 1024n * 1024n,
					minReplicas: 1,
					maxReplicas: 10,
				},
			}),
		})
		.on(ResourceService, {
			listRegions: () => ({ regions: [{ region: REGION, availability: RegionAvailability.AVAILABLE }] }),
			listWorkspaceResources: () => ({ resources: [] }),
			createResource: () => ({ resourceId: "res-1" }),
		})
		.on(DomainService, { listAppDomains: () => ({ appDomains: [] }) })
		.on(DeploymentService, {
			resolveImage: (req) => ({ image: req.image }),
			createDeployment: () => ({}),
		});
}

async function openDraft(api: FakeApi) {
	const draft: Draft = {
		id: "draft-1",
		image: "registry.example.com/acme/shop:1",
		name: "shop",
		slug: "shop",
		createdMs: 0,
		edits: { isPublic: false, port: "8080" },
	};
	localStorage.setItem(draftsKey(ORG, WORKSPACE, env.id), JSON.stringify([draft]));
	await renderApp(
		<NuqsAdapter>
			<DraftSheet orgId={ORG} workspaceId={WORKSPACE} env={env} draftId={draft.id} />
		</NuqsAdapter>,
		{ api },
	);
	await page.getByRole("button", { name: /^Scaling/ }).click();
}

async function increaseThenAutoscale() {
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await page.getByRole("switch", { name: "Autoscaling", exact: true }).click();
}

test("turning on autoscaling right after increasing replicas keeps the increase", async () => {
	await openDraft(fakeApi());
	await increaseThenAutoscale();
	await expect.element(page.getByText("Autoscaling, 2 to 3 replicas per region")).toBeVisible();
	const stored = JSON.parse(localStorage.getItem(draftsKey(ORG, WORKSPACE, env.id)) ?? "[]") as Draft[];
	expect(stored[0]?.edits).toMatchObject({ replicas: 2, maxReplicas: 3 });
});

test("the deployed resource carries the replica range chosen in the draft", async () => {
	const api = fakeApi();
	await openDraft(api);
	await increaseThenAutoscale();
	await expect.element(page.getByText("Autoscaling, 2 to 3 replicas per region")).toBeVisible();
	await page.getByRole("button", { name: "Deploy shop" }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [created] = api.requests(ResourceService, "createResource");
	const spec = created?.spec?.spec;
	expect(spec?.case === "service" ? spec.value.regions[REGION] : undefined).toMatchObject({
		minReplicas: 2,
		maxReplicas: 3,
	});
});
