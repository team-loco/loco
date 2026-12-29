import { create } from "@bufbuild/protobuf";
import { DeploymentSchema, DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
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
	const region = details.getByRole("list", { name: "Regions" }).getByRole("listitem");
	await expect.element(region.getByText("us-ny-1", { exact: true })).toBeVisible();
	await expect.element(region.getByText("1 of 1 replicas", { exact: true })).toBeVisible();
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
	const rows = page.getByRole("dialog").getByRole("list", { name: "Regions" }).getByRole("listitem");
	await expect.element(rows.nth(0).getByText("us-ny-1", { exact: true })).toBeVisible();
	await expect.element(rows.nth(0).getByText("Healthy", { exact: true })).toBeVisible();
	await expect.element(rows.nth(1).getByText("eu-de-1", { exact: true })).toBeVisible();
	await expect.element(rows.nth(1).getByText("0 of 1 replicas", { exact: true })).toBeVisible();
	await expect.element(rows.nth(1).getByText("Degraded", { exact: true })).toBeVisible();
});

test.each([1, 2])("a job in %i region(s) shows the outcome of its newest run once", async (count) => {
	const names = ["us-ny-1", "eu-de-1"].slice(0, count);
	const job = create(ResourceSchema, {
		id: "res-nightly",
		workspaceId: "wks-1",
		slug: "nightly",
		name: "nightly",
		type: ResourceType.JOB,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule: "@daily" } } } }],
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.HEALTHY,
				regions: names.map((region) => ({ region, status: ResourceStatus.HEALTHY, desiredReplicas: 1 })),
			},
		],
	});
	const api = mapApi("PUBLIC_URL", [job, API]).on(ResourceService, {
		queryJobActivity: () => ({
			jobs: [{ resourceId: job.id, lastFinishedRun: { outcome: JobRunOutcome.FAILED } }],
		}),
	});
	await openMap(api);
	await page.getByRole("button", { name: /^nightly, / }).click();
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("Failing", { exact: true })).toBeVisible();
	await expect.element(details.getByText("us-ny-1", { exact: true })).toBeVisible();
	if (count === 2) await expect.element(details.getByText("eu-de-1", { exact: true })).toBeVisible();
	await expect.element(details.getByText("Healthy", { exact: true })).not.toBeInTheDocument();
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
