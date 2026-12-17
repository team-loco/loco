import { Code, ConnectError } from "@connectrpc/connect";
import { BuildService, CreateGitHubBuildResponseSchema } from "@gen/loco/build/v1/build_pb";
import { create } from "@bufbuild/protobuf";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { RegionAvailability, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { EMPTY_SOURCE } from "@/lib/github-source";
import { EAST, REGION, draft, env, regionInventory, renderService, serviceFixture } from "../scaling/service-fixture";
import { githubBuild } from "../github/github-fixture";

const deploy = () => page.getByRole("button", { name: "Deploy shop", exact: true });

test.each([Code.ResourceExhausted, Code.Internal, Code.Aborted])(
	"a deployment request the API answered with %s removes the new service",
	async (code) => {
		const service = serviceFixture();
		service.api.on(DeploymentService, {
			createDeployment: () => {
				throw new ConnectError("no capacity", code);
			},
		});
		const { api } = await renderService(service, draft({ isPublic: false, port: "8080" }));
		await deploy().click();
		await expect.element(page.getByRole("alert")).toMatchTextContent(/^Couldn't deploy .*: No capacity\.$/);
		expect(api.requests(ResourceService, "deleteResource")).toHaveLength(1);
	},
);

test("a deployment request whose reply is lost keeps the new service and tells the person to check it", async () => {
	const service = serviceFixture();
	service.api.unreachable(DeploymentService, "createDeployment");
	const { api } = await renderService(service, draft({ isPublic: false, port: "8080" }));
	await deploy().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent(/may have been deployed\. Check it before deploying again\.$/);
	expect(api.requests(ResourceService, "deleteResource")).toHaveLength(0);
	await expect.element(page.getByRole("link", { name: "Open resource", exact: true })).toBeVisible();
});

test("one rejected request for two regions shows its error once", async () => {
	const service = serviceFixture();
	service.api.on(DeploymentService, {
		createDeployment: () => {
			throw new ConnectError("no capacity", Code.ResourceExhausted);
		},
	});
	service.api.on(ResourceService, {
		deleteResource: () => {
			throw new ConnectError("gone wrong", Code.Unavailable);
		},
	});
	const { api } = await renderService(service, draft({ isPublic: false, port: "8080", regions: [REGION, EAST] }));
	await deploy().click();
	await expect.poll(() => api.requests(ResourceService, "deleteResource")).toHaveLength(1);
	await expect.element(page.getByRole("alert")).toMatchTextContent("No capacity.");
	await expect.element(page.getByRole("alert")).not.toMatchTextContent(REGION);
});

test("retrying a failed build keeps the regions the service was created with", async () => {
	const service = serviceFixture();
	let attempts = 0;
	let shifted = false;
	service.api
		.on(ResourceService, {
			listRegions: () => ({
				regions: regionInventory.map((r) => {
					if (!shifted) return r;
					if (r.region === REGION) return { ...r, availability: RegionAvailability.FULL };
					if (r.region === EAST) return { ...r, availability: RegionAvailability.AVAILABLE };
					return r;
				}),
			}),
			getResource: () => ({
				resource: {
					id: "res-1",
					environments: [
						{
							environmentId: env.id,
							revision: 1n,
							spec: { spec: { case: "service", value: { regions: { [REGION]: { enabled: true } } } } },
						},
					],
				},
			}),
		})
		.on(GitHubService, {
			getSource: () => ({ revision: 5n }),
			setSource: () => ({ revision: 6n }),
		})
		.on(BuildService, {
			createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
		})
		.on(DeploymentService, {
			createDeployment: (request) => {
				attempts += 1;
				if (attempts === 1) throw new ConnectError("no capacity", Code.ResourceExhausted);
				return { deploymentId: `dep-${request.regions.join("+")}` };
			},
		});
	const { api, queryClient } = await renderService(service, {
		...draft(),
		image: "",
		edits: {
			source: {
				...EMPTY_SOURCE,
				installationId: "7",
				repository: "acme/web",
				branch: "main",
				folder: ".",
			},
			isPublic: false,
			port: "8080",
		},
	});
	await deploy().click();
	await expect.element(page.getByRole("button", { name: "Retry deployment", exact: true })).toBeEnabled();
	shifted = true;
	const lookups = api.requests(ResourceService, "listRegions").length;
	await queryClient.invalidateQueries();
	await expect.poll(() => api.requests(ResourceService, "listRegions").length).toBeGreaterThan(lookups);
	await expect.element(page.getByText("Full", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	expect(api.requests(DeploymentService, "createDeployment").map((r) => r.regions)).toEqual([[REGION], [REGION]]);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(0);
});
