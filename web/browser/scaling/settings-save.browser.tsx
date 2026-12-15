import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import {
	DeploymentService,
	DeploymentPlacementSchema,
	RegionDeploymentTargetSchema,
	ScalersSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { openGroup } from "../fixture";
import { discard, EAST, WEST, renderResource, settingsFixture, save } from "../settings/settings-fixture";

const section = () => page.getByRole("region", { name: "Scaling", exact: true });
const autoscaling = () => section().getByRole("switch", { name: "Autoscaling", exact: true });
const target = () => page.getByRole("slider", { name: "CPU target (%)", exact: true });

test("one scaling control updates every region, retains a failed draft and focuses its error", async () => {
	const fixture = settingsFixture({ regions: [WEST, EAST] });
	let failing = true;
	fixture.api.on(ResourceService, {
		updateResource: () => {
			if (failing) throw new ConnectError("fixture rejected scaling", Code.Unavailable);
			return {};
		},
	});
	await renderResource(fixture, { group: "compute", shell: true });
	await expect.element(section().getByRole("switch")).toHaveLength(1);
	await autoscaling().click();
	await section().getByRole("button", { name: "Increase maximum replicas", exact: true }).click();
	target().element().focus();
	await userEvent.keyboard("{ArrowLeft}");
	const chosen = 65;
	await expect.element(section().getByRole("group", { name: "Maximum replicas", exact: true })).toMatchTextContent("3");
	await expect.element(section()).toMatchTextContent(`Adds replicas when average CPU stays above ${String(chosen)}%`);
	await expect.element(page.getByRole("region", { name: "Size", exact: true })).toMatchTextContent("1–3 × (");
	await openGroup("Danger zone");
	await expect
		.element(page.getByRole("region", { name: "Danger zone", exact: true }))
		.toMatchTextContent("Removes it from every region, along with its domains and variables.");
	await openGroup("General");
	await expect.element(page.getByRole("region", { name: "General", exact: true })).toBeVisible();
	await save().click();
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await expect.element(section()).toMatchTextContent("Regions: Fixture rejected scaling.");
	await expect.element(section()).toHaveFocus();
	await expect
		.poll(() => {
			const { top } = section().element().getBoundingClientRect();
			return top >= 0 && top < innerHeight;
		})
		.toBe(true);
	await expect
		.element(page.getByRole("region", { name: "Regions", exact: true }))
		.not.toMatchTextContent("Fixture rejected scaling");
	await expect.element(page.getByText(/^Some changes to/)).toBeVisible();
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await page.getByRole("button", { name: "Resource settings", exact: true }).click();
	await expect.element(section()).toMatchTextContent("Regions: Fixture rejected scaling.");
	await expect.element(section()).not.toHaveFocus();
	await expect.element(target()).toHaveAttribute("aria-valuenow", String(chosen));
	await expect.element(section().getByRole("group", { name: "Maximum replicas", exact: true })).toMatchTextContent("3");
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0];
	for (const region of [WEST, EAST])
		expect(request?.regions?.targets[region]).toMatchObject({
			minReplicas: 1,
			maxReplicas: 3,
			scalers: { enabled: true, cpuTarget: chosen },
		});
	failing = false;
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
	await expect.element(section()).not.toMatchTextContent("Fixture rejected scaling");
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(2);
});

test("reverting autoscaling clears its draft and observability retries one multi-region snapshot", async () => {
	const fixture = settingsFixture({ regions: [WEST, EAST] });
	// Both regions run the same configuration, so the save can be grouped.
	for (const deployment of fixture.state.deployments) {
		if (deployment.spec?.spec.case !== "service") throw new Error("Missing service");
		deployment.spec.spec.value.regions = {
			[WEST]: create(RegionDeploymentTargetSchema, { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 }),
			[EAST]: create(RegionDeploymentTargetSchema, { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 }),
		};
	}
	const deployment = fixture.state.deployments[0];
	if (deployment === undefined) throw new Error("Missing deployment");
	deployment.placements.push(create(DeploymentPlacementSchema, { region: EAST, live: true }));
	fixture.state.deployments = [deployment];
	let failing = true;
	fixture.api.on(DeploymentService, {
		createDeployment: (request) => {
			if (failing) throw new ConnectError("fixture rejected observability", Code.Unavailable);
			for (const snapshot of fixture.state.deployments) snapshot.spec = request.spec;
			return { deploymentId: "saved" };
		},
	});
	await renderResource(fixture, { group: "compute" });
	await autoscaling().click();
	target().element().focus();
	await userEvent.keyboard("{ArrowLeft}");
	await autoscaling().click();
	await expect.element(discard()).not.toBeInTheDocument();
	await openGroup("Environment");
	const sdk = page.getByRole("switch", { name: "Configure SDK environment", exact: true });
	await expect.element(sdk).toBeChecked();
	sdk.element().focus();
	await userEvent.keyboard(" ");
	await expect.element(sdk).not.toBeChecked();
	await save().click();
	const observability = page.getByRole("region", { name: "Observability", exact: true });
	await expect.element(observability).toMatchTextContent("Fixture rejected observability.");
	await expect.element(observability).toHaveFocus();
	await expect.element(sdk).not.toBeChecked();
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	failing = false;
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
	await expect.element(sdk).not.toBeChecked();
	await sdk.click();
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
	await expect.element(sdk).toBeChecked();
	const sent = fixture.api.requests(DeploymentService, "createDeployment");
	expect(sent).toHaveLength(3);
	for (const [index, request] of sent.entries()) {
		expect(request.regions.toSorted()).toEqual([WEST, EAST].toSorted());
		expect(request.spec?.spec).toMatchObject({
			case: "service",
			value: { observability: { injectOtel: index === 2 } },
		});
	}
});

test("off-step CPU targets stay unchanged and mixed regional scaling explains its shared baseline", async () => {
	const fixture = settingsFixture({ regions: [WEST, EAST] });
	for (const [index, deployment] of fixture.state.deployments.entries()) {
		if (deployment.spec?.spec.case !== "service") throw new Error("Missing service");
		const name = index === 0 ? WEST : EAST;
		Object.assign(deployment.spec.spec.value.regions[name]!, {
			minReplicas: index + 1,
			maxReplicas: 3,
			scalers: create(ScalersSchema, { enabled: true, cpuTarget: 72 }),
		});
	}
	await renderResource(fixture, { group: "compute" });
	await expect.element(target()).toHaveAttribute("aria-valuenow", "72");
	await expect.element(section().getByText("72%", { exact: true })).toBeVisible();
	await expect.element(discard()).not.toBeInTheDocument();
	await expect
		.element(
			section().getByText("Regions scale differently now. Saving applies these values to every region.", {
				exact: true,
			}),
		)
		.toBeVisible();
	await expect.element(section().getByRole("switch")).toHaveLength(1);
});

const sampling = () => page.getByRole("textbox", { name: "Trace sampling", exact: true });

test("trace sampling saves with the deployment, rejects out-of-range input and reverts", async () => {
	const fixture = settingsFixture();
	fixture.api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "saved" }) });
	await renderResource(fixture, { group: "env" });
	await expect.element(sampling()).toHaveValue("100");
	await sampling().fill("101");
	const observability = page.getByRole("region", { name: "Observability", exact: true });
	await expect.element(observability).toMatchTextContent("A whole number from 0 to 100");
	await expect.element(sampling()).toBeInvalid();
	await save().click();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await sampling().fill("25");
	await expect.element(observability).not.toMatchTextContent("A whole number from 0 to 100");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await sampling().fill("100");
	await expect.element(discard()).not.toBeInTheDocument();
	await sampling().fill("25");
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
	const [request] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(request?.spec?.spec).toMatchObject({
		case: "service",
		value: { observability: { injectOtel: true, traceSampling: 25 } },
	});
});

test("trace sampling is read-only for a resource managed by loco.yaml", async () => {
	const fixture = settingsFixture();
	fixture.state.resource.partial = "app";
	await renderResource(fixture, { group: "env" });
	await expect.element(page.getByRole("switch", { name: "Configure SDK environment", exact: true })).toBeDisabled();
	await expect.element(sampling()).toBeDisabled();
});
