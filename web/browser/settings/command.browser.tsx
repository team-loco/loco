import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import {
	DeploymentSchema,
	DeploymentSpecSchema,
	DeploymentService,
	BuildSourceSchema,
	CronDeploymentSpecSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceType, ResourceSpecSchema } from "@gen/loco/resource/v1/resource_pb";
import { DIGEST, WEST, renderSettings, renderResource, settingsFixture } from "./settings-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const discard = () => page.getByRole("button", { name: "Discard", exact: true });
async function save() {
	await page.getByRole("button", { name: "Save & redeploy", exact: true }).click();
	await expect.element(discard()).not.toBeInTheDocument();
}

test("command overrides save as entries, reconcile from the snapshot, revert and clear", async () => {
	const { api } = await renderSettings(settingsFixture({ command: true }));
	await expect.element(field("Command")).toHaveValue("");
	await expect.element(field("Command")).toHaveAttribute("placeholder", "/stored/start");
	await expect.element(field("Arguments")).toHaveValue("-text=old");
	await expect.element(field("Arguments")).toHaveAttribute("placeholder", "--name=hello world\n--port=8080");
	await expect.element(discard()).not.toBeInTheDocument();
	expect(api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
	await field("Command").fill("/http-echo");
	await expect.element(field("Arguments")).toHaveAttribute("placeholder", "No arguments");
	await expect.element(page.getByText("Replaces the image CMD")).not.toBeInTheDocument();
	await field("Arguments").fill("-listen=:8080\n\n-text=hello, world\n");
	await expect.element(page.getByText("2 unsaved changes", { exact: true })).toBeVisible();
	await save();
	const [sent] = api.requests(DeploymentService, "createDeployment");
	expect(sent?.spec?.spec).toMatchObject({
		case: "service",
		value: { command: ["/http-echo"], args: ["-listen=:8080", "-text=hello, world"] },
	});
	await expect.element(field("Command")).toHaveValue("/http-echo");
	await expect.element(field("Arguments")).toHaveValue("-listen=:8080\n-text=hello, world");
	await field("Arguments").fill("\n");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await field("Arguments").fill("-listen=:8080\n-text=hello, world");
	await expect.element(discard()).not.toBeInTheDocument();
	await field("Command").fill("");
	await field("Arguments").fill("");
	await save();
	expect(api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec).toMatchObject({
		case: "service",
		value: { command: [], args: [] },
	});
	await expect.element(field("Command")).toHaveValue("");
	await expect.element(field("Arguments")).toHaveValue("");
});

test("editing a pinned tag hides the pin and reconciles image command defaults after save and discard", async () => {
	const { api } = await renderSettings();
	const image = page.getByRole("region", { name: "Image", exact: true });
	const tag = field("Tag or digest");
	await expect.element(tag).toHaveValue("1");
	await expect.element(image).toMatchTextContent(`Pinned to ${DIGEST}`);
	await tag.fill("2");
	await expect.element(image.getByText(/Pinned to/)).not.toBeInTheDocument();
	await expect.element(field("Command")).toHaveAttribute("placeholder", "/edited/start");
	await save();
	expect(api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { build: { image: "registry.example.com/echo:2" } },
	});
	await expect.element(tag).toHaveValue("2");
	await expect.element(image).toMatchTextContent(`Pinned to ${DIGEST}`);
	await expect.element(field("Command")).toHaveAttribute("placeholder", "/edited/start");
	await tag.fill("3");
	await expect
		.poll(() => api.requests(DeploymentService, "resolveImage").some((request) => request.image.endsWith(":3")))
		.toBe(true);
	await expect.element(field("Command")).toHaveAttribute("placeholder", "Uses the image's ENTRYPOINT");
	await expect.element(field("Arguments")).toHaveAttribute("placeholder", "Uses the image's CMD");
	await tag.fill("4");
	await expect.element(field("Arguments")).toHaveAttribute("placeholder", "--serve");
	await expect.element(field("Command")).toHaveAttribute("placeholder", "Uses the image's ENTRYPOINT");
	await discard().click();
	await expect.element(field("Command")).toHaveAttribute("placeholder", "/edited/start");
});

test("the saved command and arguments open through the resource page's spec action", async () => {
	const fixture = settingsFixture();
	await renderResource(fixture);
	await field("Command").fill("/http-echo");
	await field("Arguments").fill("-listen=:8080\n-text=hello, world");
	await save();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toMatchObject([
		{
			spec: {
				spec: { case: "service", value: { command: ["/http-echo"], args: ["-listen=:8080", "-text=hello, world"] } },
			},
		},
	]);
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await page.getByRole("menuitem", { name: "View spec", exact: true }).click();
	const dialog = page.getByRole("dialog");
	await expect.element(dialog).toMatchTextContent("- /http-echo");
	await expect.element(dialog).toMatchTextContent('- "-listen=:8080"');
	await expect.element(dialog).toMatchTextContent('- "-text=hello, world"');
	await userEvent.keyboard("{Escape}");
	await expect.element(dialog).not.toBeInTheDocument();
});

test("cron settings use stored image command defaults without creating overrides", async () => {
	const fixture = settingsFixture();
	const build = create(BuildSourceSchema, {
		type: "image",
		image: "registry.example.com/backup:1",
		entrypoint: ["/stored/start"],
		cmd: ["--name=hello world", "--port=8080"],
	});
	fixture.state.resource.type = ResourceType.CRON;
	const configuration = fixture.state.resource.environments[0];
	const deployment = fixture.state.deployments[0];
	if (configuration === undefined || deployment === undefined) throw new Error("Missing cron fixture");
	configuration.spec = create(ResourceSpecSchema, {
		spec: {
			case: "cron",
			value: {
				schedule: "0 3 * * *",
				timeoutSeconds: 300,
				observability: { injectOtel: true },
				regions: { [WEST]: { enabled: true, cpu: "100m", memory: "128Mi" } },
			},
		},
	});
	const cronDeployment = create(DeploymentSchema, {
		id: deployment.id,
		resourceId: deployment.resourceId,
		environmentId: deployment.environmentId,
		status: deployment.status,
		placements: deployment.placements,
		spec: create(DeploymentSpecSchema, {
			spec: {
				case: "cron",
				value: create(CronDeploymentSpecSchema, {
					build,
					schedule: "0 3 * * *",
					timeoutSeconds: 300,
					observability: { injectOtel: true },
					regions: { [WEST]: { cpu: "100m", memory: "128Mi" } },
				}),
			},
		}),
	});
	fixture.state.deployments = [cronDeployment];
	await renderResource(fixture);
	await expect.element(field("Command")).toHaveAttribute("placeholder", "/stored/start");
	await expect.element(field("Arguments")).toHaveAttribute("placeholder", "--name=hello world\n--port=8080");
	await expect.element(field("Command")).toHaveValue("");
	await expect.element(field("Arguments")).toHaveValue("");
	await expect.element(discard()).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
});
