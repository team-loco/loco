import { create } from "@bufbuild/protobuf";
import { DeploymentSchema, DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { API, box, mapApi, openMap, service } from "./map-fixture";

const IMAGE =
	"registry.example.com/team/http-echo@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";

function withRegions(
	slug: string,
	regions: { region: string; status: ResourceStatus; ready: number }[],
	overall: ResourceStatus,
) {
	const resource = service(
		slug,
		regions.map((r) => r.region),
	);
	resource.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: overall,
				regions: regions.map((r) => ({
					region: r.region,
					status: r.status,
					deploymentId: `dep-${slug}`,
					desiredReplicas: 1,
					readyReplicas: r.ready,
				})),
			},
		],
	}).environmentStatuses;
	return resource;
}

const withImage = (api: ReturnType<typeof mapApi>) => {
	const deployment = (id: string) =>
		create(DeploymentSchema, {
			id,
			status: DeploymentStatus.RUNNING,
			build: { type: "image", image: IMAGE },
		});
	return api.on(DeploymentService, {
		getDeployment: (request) => ({ deployment: deployment(request.deploymentId) }),
	});
};

test("a service in one region shows its status once, beside its name", async () => {
	const web = withRegions(
		"web",
		[{ region: "us-ny-1", status: ResourceStatus.HEALTHY, ready: 1 }],
		ResourceStatus.HEALTHY,
	);
	await openMap(mapApi("PUBLIC_URL", [web, API]));
	await box("web").click();
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("Healthy", { exact: true })).toBeVisible();
	expect(details.getByText("Healthy", { exact: true }).elements()).toHaveLength(1);
	await expect
		.poll(() => details.getByRole("list", { name: "Regions" }).element().textContent)
		.toBe("us-ny-11 of 1 replicas");
});

test("a service in several regions shows each region's status beside the overall one", async () => {
	const web = withRegions(
		"web",
		[
			{ region: "us-ny-1", status: ResourceStatus.HEALTHY, ready: 1 },
			{ region: "eu-de-1", status: ResourceStatus.DEGRADED, ready: 0 },
		],
		ResourceStatus.DEGRADED,
	);
	await openMap(mapApi("PUBLIC_URL", [web, API]));
	await box("web").click();
	const regions = page.getByRole("dialog").getByRole("list", { name: "Regions" });
	const rows = regions.getByRole("listitem");
	await expect.poll(() => rows.nth(0).element().textContent).toBe("us-ny-11 of 1 replicasHealthy");
	await expect.poll(() => rows.nth(1).element().textContent).toBe("eu-de-10 of 1 replicasDegraded");
});

test("a long image is shortened, and its full reference is one hover or copy away", async () => {
	const web = withRegions(
		"web",
		[{ region: "us-ny-1", status: ResourceStatus.HEALTHY, ready: 1 }],
		ResourceStatus.HEALTHY,
	);
	await openMap(withImage(mapApi("PUBLIC_URL", [web, API])));
	await box("web").click();
	const details = page.getByRole("dialog");
	await expect.element(details.getByRole("button", { name: "Copy image" })).toBeInTheDocument();
	await userEvent.hover(details.getByText(/^http-echo@sha256:/));
	await expect.element(page.getByText(IMAGE, { exact: true })).toBeVisible();
});
