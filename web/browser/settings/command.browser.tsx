import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { DeploymentService, JobDeploymentSpecSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import {
	RegionTargetSchema,
	ResourceService,
	ResourceType,
	ResourceSpecSchema,
	RunSettingsSchema,
} from "@gen/loco/resource/v1/resource_pb";
import {
	DIGEST,
	WEST,
	renderSettings,
	renderResource,
	settingsFixture,
	field,
	discard,
	saveAndWait,
	save,
	shown,
	addTo,
} from "./settings-fixture";

interface BuiltBy {
	dockerfilePath?: string;
	startCommand?: string;
	status?: BuildStatus;
	gitRepository?: string;
	sourceSize?: bigint;
}

/** The settings fixture running a build; the overrides are the build's and the saved command's. */
function builtFixture(build: BuiltBy, saved: { command?: string[]; args?: string[] } = {}) {
	const fixture = settingsFixture();
	const spec = fixture.state.deployments[0]?.spec?.spec;
	if (spec?.case !== "service" || spec.value.build === undefined) throw new Error("Missing service fixture");
	const { image } = spec.value.build;
	Object.assign(spec.value.build, { type: "dockerfile", image, buildId: "build-1", entrypoint: [], cmd: [] });
	Object.assign(spec.value, saved);
	fixture.api.on(BuildService, { getBuild: () => ({ build: builtBy(build) }) });
	return fixture;
}

const builtBy = (build: BuiltBy) => ({ id: "build-1", status: BuildStatus.SUCCEEDED, ...build });
const detectedInBuild = "Detected during the build";
const dockerfileNote = () => page.getByText(/passes this line as one argument/);

const sentRun = (api: ReturnType<typeof settingsFixture>["api"], i: number) =>
	api.requests(DeploymentService, "createDeployment")[i]?.spec?.spec.value;

test("a Railpack service edits the detected start command as one line and clears back to it", async () => {
	const { api } = await renderSettings(builtFixture({ startCommand: "npm start" }));
	const line = field("Start command");
	await expect.element(line).toHaveValue("npm start");
	await expect.element(addTo("Arguments")).not.toBeInTheDocument();
	await line.fill("npm start ");
	await expect.element(discard()).not.toBeInTheDocument();
	await line.fill("npm run worker && echo done");
	await saveAndWait();
	expect(sentRun(api, 0)).toMatchObject({ command: [], args: ["npm run worker && echo done"] });
	await expect.element(line).toHaveValue("npm run worker && echo done");
	await expect.element(page.getByText(/Runs instead of the detected/)).toMatchTextContent("npm start");
	await line.fill("");
	await expect.element(line).toHaveValue("");
	await saveAndWait();
	expect(sentRun(api, 1)).toMatchObject({ command: [], args: [] });
	await expect.element(line).toHaveValue("npm start");
});

test("a Railpack service without a detected start command says that it exits", async () => {
	await renderSettings(builtFixture({ startCommand: "" }));
	const problem = page.getByText(/The build detected no start command, so the container exits at once/);
	await expect.element(problem).toBeVisible();
	await field("Start command").fill("node server.js");
	await expect.element(problem).not.toBeInTheDocument();
});

test("a build that has not finished says the start command is detected during the build", async () => {
	await renderSettings(builtFixture({ status: BuildStatus.RUNNING }));
	await expect.element(field("Start command")).toHaveValue("");
	await expect.element(field("Start command")).toHaveAttribute("placeholder", detectedInBuild);
});

for (const [name, status] of [
	["succeeded", BuildStatus.SUCCEEDED],
	["failed", BuildStatus.FAILED],
	["canceled", BuildStatus.CANCELED],
] as const) {
	test(`a ${name} build that recorded no start command says that the next build shows it`, async () => {
		await renderSettings(builtFixture({ status }));
		await expect.element(field("Start command")).toHaveValue("");
		await expect.element(page.getByText(/The next build shows the command here/)).toBeVisible();
	});
}

for (const [name, status, detected] of [
	["awaits its source", BuildStatus.AWAITING_UPLOAD, detectedInBuild],
	["failed to download its source", BuildStatus.FAILED, "Detected during the next build"],
	["was canceled before its download", BuildStatus.CANCELED, "Detected during the next build"],
] as const) {
	test(`a GitHub build that ${name} says what a Dockerfile in the folder does with the line`, async () => {
		await renderSettings(builtFixture({ status, gitRepository: "acme/web" }));
		await expect.element(field("Start command")).toHaveAttribute("placeholder", detected);
		await expect.element(dockerfileNote()).toBeVisible();
		await expect.element(page.getByText(/runs in a bash shell/)).not.toBeInTheDocument();
	});
}

test("a saved source that names no Dockerfile says what a Dockerfile in the folder does with the line", async () => {
	const fixture = settingsFixture({ deployed: false });
	fixture.api.on(GitHubService, {
		getSource: () => ({ source: { repository: "acme/web", branch: "main", folder: "." } }),
	});
	await renderSettings(fixture);
	await expect.element(field("Start command")).toHaveAttribute("placeholder", detectedInBuild);
	await expect.element(dockerfileNote()).toBeVisible();
});

test("a saved line equal to the detected one says that later builds do not change it", async () => {
	const { api } = await renderSettings(builtFixture({ startCommand: "npm start" }, { args: ["npm start"] }));
	await expect.element(field("Start command")).toHaveValue("npm start");
	await expect.element(page.getByText(/Set here, so later builds do not change it/)).toBeVisible();
	await field("Start command").fill("npm start x");
	await expect.element(discard()).toBeVisible();
	await field("Start command").fill("npm start");
	await expect.element(discard()).not.toBeInTheDocument();
	await field("Start command").fill("");
	await saveAndWait();
	expect(sentRun(api, 0)).toMatchObject({ command: [], args: [] });
});

test("an edited line survives a build that fails to load again", async () => {
	let fails = false;
	const fixture = builtFixture({ startCommand: "npm start" });
	fixture.api.on(BuildService, {
		getBuild: () => {
			if (fails) throw new ConnectError("builds are down", Code.Unavailable);
			return { build: builtBy({ startCommand: "npm start" }) };
		},
	});
	const { queryClient } = await renderResource(fixture);
	await field("Start command").fill("npm run worker");
	fails = true;
	const before = fixture.api.requests(BuildService, "getBuild").length;
	void queryClient.invalidateQueries();
	await expect.poll(() => fixture.api.requests(BuildService, "getBuild").length).toBeGreaterThan(before);
	await expect.poll(() => queryClient.isFetching()).toBe(0);
	await expect.element(field("Start command")).toHaveValue("npm run worker");
	await expect.element(page.getByText("Couldn’t load the start command")).not.toBeInTheDocument();
});

test("the start command row names the image only once its build is read", async () => {
	const fixture = builtFixture({ startCommand: "npm start" });
	const answer = Promise.withResolvers<void>();
	fixture.api.on(BuildService, {
		getBuild: async () => {
			await answer.promise;
			throw new ConnectError("no build", Code.NotFound);
		},
	});
	await renderSettings(fixture);
	const row = page.getByRole("button", { name: /^Start command/ });
	await expect.element(row).toMatchTextContent("Loading");
	answer.resolve();
	await expect.element(row).toMatchTextContent("Unavailable");
});

test("with nothing deployed, a start command saves for the next deployment and keeps the variables", async () => {
	const fixture = settingsFixture({ deployed: false });
	const environment = fixture.state.resource.environments[0];
	const service = environment?.spec?.spec;
	if (environment === undefined || service?.case !== "service") throw new Error("Missing environment fixture");
	service.value.regions = { [WEST]: create(RegionTargetSchema, { enabled: true, cpu: "100m", memory: "128Mi" }) };
	const storeRun = (args: string[]) => {
		const build = { type: "dockerfile", buildId: "build-1" };
		environment.run = create(RunSettingsSchema, { build, env: { LOG_LEVEL: "info" }, args });
	};
	storeRun([]);
	environment.runRevision = 3n;
	fixture.api.on(BuildService, { getBuild: () => ({ build: builtBy({ startCommand: "npm start" }) }) });
	fixture.api.on(ResourceService, {
		updateResource: ({ run }) => {
			storeRun(run?.args ?? []);
			return {};
		},
	});
	await renderSettings(fixture);
	await expect.element(field("Start command")).toHaveValue("npm start");
	await field("Start command").fill("npm run worker");
	await page.getByRole("button", { name: /^Save/ }).click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]).toMatchObject({
		runRevision: 3n,
		run: { env: { LOG_LEVEL: "info" }, command: [], args: ["npm run worker"] },
	});
	expect(fixture.api.requests(ResourceService, "updateResource")[0]?.run?.build).toBeUndefined();
	await expect.element(field("Start command")).toHaveValue("npm run worker");
});

test("overrides of a Railpack service that are not one line stay in the two fields", async () => {
	await renderSettings(builtFixture({ startCommand: "npm start" }, { command: ["/serve"], args: ["--port=80"] }));
	await expect.element(field("Command 1")).toHaveValue("/serve");
	await expect.element(field("Arguments 1")).toHaveValue("--port=80");
	await page.getByRole("button", { name: "Remove Command 1" }).click();
	await expect.element(field("Start command")).toHaveValue("--port=80");
});

test("a Dockerfile build keeps the two fields and shows a start line saved before it", async () => {
	await renderSettings(builtFixture({ dockerfilePath: "Dockerfile" }, { args: ["npm run worker"] }));
	await expect.element(field("Arguments 1")).toHaveValue("npm run worker");
	await expect.element(shown("Command")).toMatchTextContent("Uses the image's ENTRYPOINT");
	await expect.element(field("Start command")).not.toBeInTheDocument();
});

test("command overrides save as entries, reconcile from the snapshot, revert and clear", async () => {
	const { api } = await renderSettings(settingsFixture({ command: true }));
	await expect.element(page.getByText("/stored/start", { exact: true })).toBeVisible();
	await expect.element(field("Arguments 1")).toHaveValue("-text=old");
	await expect.element(discard()).not.toBeInTheDocument();
	expect(api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
	await addTo("Command").click();
	await field("Command 1").fill("/http-echo");
	await field("Arguments 1").fill("-listen=:8080");
	await addTo("Arguments").click();
	await field("Arguments 2").fill("-text=hello, world");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Source: Start command", { exact: true })).toBeVisible();
	await saveAndWait();
	const [sent] = api.requests(DeploymentService, "createDeployment");
	expect(sent?.spec?.spec).toMatchObject({
		case: "service",
		value: { command: ["/http-echo"], args: ["-listen=:8080", "-text=hello, world"] },
	});
	await expect.element(field("Command 1")).toHaveValue("/http-echo");
	await expect.element(field("Arguments 2")).toHaveValue("-text=hello, world");
	await addTo("Arguments").click();
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Remove Arguments 3" }).click();
	await expect.element(discard()).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Remove Command 1" }).click();
	await page.getByRole("button", { name: "Remove Arguments 2" }).click();
	await page.getByRole("button", { name: "Remove Arguments 1" }).click();
	await saveAndWait();
	expect(api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec).toMatchObject({
		case: "service",
		value: { command: [], args: [] },
	});
	await expect.element(field("Command 1")).not.toBeInTheDocument();
	await expect.element(field("Arguments 1")).not.toBeInTheDocument();
});

test("a multi-line argument and an empty argument save exactly as typed", async () => {
	const { api } = await renderSettings(settingsFixture());
	await addTo("Command").click();
	await field("Command 1").fill("/bin/sh");
	for (const [i, text] of ["-c", "echo one\necho two", ""].entries()) {
		await addTo("Arguments").click();
		await field(`Arguments ${(i + 1).toString()}`).fill(text);
	}
	await expect.element(field("Arguments 2")).toHaveValue("echo one\necho two");
	await saveAndWait();
	expect(api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { command: ["/bin/sh"], args: ["-c", "echo one\necho two", ""] },
	});
	await expect.element(field("Arguments 2")).toHaveValue("echo one\necho two");
	await expect.element(field("Arguments 3")).toHaveValue("");
});

test("an empty command entry is refused before any request, an empty argument is not", async () => {
	const { api } = await renderSettings(settingsFixture());
	await addTo("Command").click();
	await expect.element(page.getByText("A command entry can't be empty", { exact: true })).toBeVisible();
	await save().click();
	await expect.element(page.getByText("A command entry can't be empty", { exact: true })).toBeVisible();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await addTo("Arguments").click();
	await field("Command 1").fill("/serve");
	await expect.element(page.getByText("A command entry can't be empty", { exact: true })).not.toBeInTheDocument();
	await saveAndWait();
	expect(api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { command: ["/serve"], args: [""] },
	});
});

test("editing one argument leaves the others as they were", async () => {
	const { api } = await renderSettings(settingsFixture());
	const original = ["-c", "echo one\necho two", "", "last"];
	for (const [i, text] of original.entries()) {
		await addTo("Arguments").click();
		await field(`Arguments ${(i + 1).toString()}`).fill(text);
	}
	await saveAndWait();
	await addTo("Arguments").click();
	await field("Arguments 5").fill("new");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await saveAndWait();
	expect(api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec).toMatchObject({
		case: "service",
		value: { args: [...original, "new"] },
	});
});

test("editing a pinned tag hides the pin and reconciles image command defaults after save and discard", async () => {
	const { api } = await renderSettings();
	const image = page.getByRole("region", { name: "Deploy from", exact: true });
	const tag = field("Tag or digest");
	await expect.element(tag).toHaveValue("1");
	await expect.element(image).toMatchTextContent(`Pinned to ${DIGEST}`);
	await tag.fill("2");
	await expect.element(image.getByText(/Pinned to/)).not.toBeInTheDocument();
	await expect.element(shown("Command")).toMatchTextContent("/edited/start");
	await saveAndWait();
	expect(api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { build: { image: "registry.example.com/echo:2" } },
	});
	await expect.element(tag).toHaveValue("2");
	await expect.element(image).toMatchTextContent(`Pinned to ${DIGEST}`);
	await expect.element(shown("Command")).toMatchTextContent("/edited/start");
	await tag.fill("3");
	await expect
		.poll(() => api.requests(DeploymentService, "resolveImage").some((request) => request.image.endsWith(":3")))
		.toBe(true);
	await expect.element(shown("Command")).toMatchTextContent("Uses the image's ENTRYPOINT");
	await expect.element(shown("Arguments")).toMatchTextContent("Uses the image's CMD");
	await tag.fill("4");
	await expect.element(shown("Arguments")).toMatchTextContent("--serve");
	await expect.element(shown("Command")).toMatchTextContent("Uses the image's ENTRYPOINT");
	await discard().click();
	await expect.element(shown("Command")).toMatchTextContent("/edited/start");
});

test("the saved command and arguments open through the resource page's spec action", async () => {
	const fixture = settingsFixture();
	await renderResource(fixture);
	await addTo("Command").click();
	await field("Command 1").fill("/http-echo");
	await addTo("Arguments").click();
	await field("Arguments 1").fill("-listen=:8080");
	await addTo("Arguments").click();
	await field("Arguments 2").fill("-text=hello, world");
	await saveAndWait();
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

function asJob(fixture: ReturnType<typeof settingsFixture>) {
	fixture.state.resource.type = ResourceType.JOB;
	const configuration = fixture.state.resource.environments[0];
	const spec = fixture.state.deployments[0]?.spec;
	if (configuration === undefined || spec?.spec.case !== "service") throw new Error("Missing job fixture");
	configuration.spec = create(ResourceSpecSchema, {
		spec: {
			case: "job",
			value: {
				schedule: "0 3 * * *",
				timeoutSeconds: 300,
				observability: { injectOtel: true, traceSampling: 100 },
				regions: { [WEST]: { enabled: true, cpu: "100m", memory: "128Mi" } },
			},
		},
	});
	const build = spec.spec.value.build;
	if (build === undefined) throw new Error("Missing job image fixture");
	build.image = "registry.example.com/backup:1";
	spec.spec = {
		case: "job",
		value: create(JobDeploymentSpecSchema, {
			build,
			schedule: "0 3 * * *",
			timeoutSeconds: 300,
			observability: { injectOtel: true, traceSampling: 100 },
			regions: { [WEST]: { cpu: "100m", memory: "128Mi" } },
		}),
	};
	return fixture;
}

test("job settings use stored image command defaults without creating overrides", async () => {
	const fixture = asJob(settingsFixture());
	await renderResource(fixture);
	await expect.element(shown("Command")).toMatchTextContent("/stored/start");
	await expect.element(shown("Arguments")).toMatchTextContent("--name=hello world --port=8080");
	await expect.element(field("Command 1")).not.toBeInTheDocument();
	await expect.element(field("Arguments 1")).not.toBeInTheDocument();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
});

test("a job built with Railpack edits its start command as one line", async () => {
	await renderResource(asJob(builtFixture({ startCommand: "node backup.js" })));
	await expect.element(field("Start command")).toHaveValue("node backup.js");
	await field("Start command").fill("node backup.js --full");
	await expect.element(discard()).toBeVisible();
	await expect.element(shown("Arguments")).not.toBeInTheDocument();
});

test("a job without a detected start command says that its runs do nothing", async () => {
	await renderResource(asJob(builtFixture({ startCommand: "" })));
	await expect.element(page.getByText(/each run does nothing and still counts as succeeded/)).toBeVisible();
	await field("Start command").fill("node backup.js");
	await expect.element(page.getByText(/so each run needs this one/)).toBeVisible();
});
