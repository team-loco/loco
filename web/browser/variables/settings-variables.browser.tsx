import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { openGroup } from "../fixture";
import { addTo, discard, field, renderResource, saveAndWait, settingsFixture } from "../settings/settings-fixture";

const variables = () => page.getByRole("region", { name: /^Variables/ });
const value = (name: string) => page.getByLabelText(`Value of ${name}`, { exact: true });

test("variables validate new rows, choose resource references and reconcile saves, later edits and removals", async () => {
	const fixture = settingsFixture();
	const initialEnv = { LOG_LEVEL: "info", SESSION_KEY: "${{ secrets.SESSION_KEY }}" };
	for (const deployment of fixture.state.deployments) {
		if (deployment.spec?.spec.case !== "service") throw new Error("Missing service");
		deployment.spec.spec.value.env = initialEnv;
	}
	fixture.api.on(SecretService, { listSecrets: () => ({ secrets: [{ name: "SESSION_KEY" }] }) });
	fixture.api.on(ResourceService, {
		getResourceEnv: () => {
			const snapshot = fixture.state.deployments[0]?.spec?.spec;
			if (snapshot?.case !== "service") throw new Error("Missing service snapshot");
			return { env: snapshot.value.env };
		},
		listResourceOutputs: () => ({
			resources: [
				{
					resourceId: "res-1",
					resourceSlug: "web",
					outputs: [{ key: "PRIVATE_URL", value: "http://web:8080", builtIn: true }],
				},
				{
					resourceId: "res-split",
					resourceSlug: "split",
					outputs: [{ key: "PRIVATE_URL", value: "http://split:8080", builtIn: true }],
				},
			],
		}),
	});
	await renderResource(fixture, { group: "env" });
	await expect.element(value("LOG_LEVEL")).toHaveValue("info");
	await expect.element(value("SESSION_KEY")).toHaveValue("${{ secrets.SESSION_KEY }}");
	await expect.element(variables().getByText("secret in Production, value hidden", { exact: true })).toBeVisible();
	await expect.element(variables()).toMatchTextContent("Plain values, visible to anyone who can read this resource.");
	await expect
		.element(variables())
		.toMatchTextContent("For anything sensitive, refer to a secret with ${{ secrets.NAME }}.");
	await expect.element(variables().getByRole("link", { name: /^Manage secrets in Production/ })).toBeVisible();
	await expect
		.element(variables().getByText("Other resources in this environment can use these to reach web.", { exact: true }))
		.toBeVisible();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	try {
		await variables().getByRole("button", { name: "Copy ${{ web.PRIVATE_URL }}", exact: true }).click();
		expect(copy).toHaveBeenLastCalledWith("${{ web.PRIVATE_URL }}");
	} finally {
		copy.mockRestore();
	}
	await variables().getByRole("button", { name: "Use PRIVATE_URL in another resource", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "split", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
	await variables().getByRole("button", { name: "Add", exact: true }).click();
	await page.getByLabelText("Name of new variable", { exact: true }).fill("LOG_LEVEL");
	await expect.element(variables().getByText("LOG_LEVEL is already a variable.", { exact: true })).toBeVisible();
	await page.getByLabelText("Name of LOG_LEVEL", { exact: true }).last().fill("feature_flags");
	await expect.element(page.getByLabelText("Name of feature_flags", { exact: true })).toHaveValue("feature_flags");
	await page.getByLabelText("Name of feature_flags", { exact: true }).fill("FEATURE_FLAGS");
	await value("FEATURE_FLAGS").fill("${{ secrets.NOPE }}");
	await expect.element(variables().getByText("No secret named NOPE in Production", { exact: true })).toBeVisible();
	await value("FEATURE_FLAGS").fill("beta");
	await expect.element(variables().getByText("new", { exact: true })).toHaveLength(1);
	await variables().getByRole("button", { name: "Add", exact: true }).click();
	await variables().getByRole("button", { name: "Add reference", exact: true }).last().click();
	const picker = page.getByRole("dialog", { name: "Add a reference" });
	await expect.element(picker.getByText("Secrets in Production", { exact: true })).toBeVisible();
	await picker.getByPlaceholder("Search secrets and resources").fill("split.private_url");
	await picker.getByRole("option", { name: /^split\.PRIVATE_URL/ }).click();
	await expect.element(picker).not.toBeInTheDocument();
	await expect.element(value("SPLIT_URL")).toHaveValue("${{ split.PRIVATE_URL }}");
	await expect.element(variables().getByText("→ http://split:8080", { exact: true })).toBeVisible();
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await saveAndWait();
	await expect.element(page.getByRole("status")).toMatchTextContent("Rolling out in us-ca-1.");
	const env = {
		LOG_LEVEL: "info",
		SESSION_KEY: "${{ secrets.SESSION_KEY }}",
		FEATURE_FLAGS: "beta",
		SPLIT_URL: "${{ split.PRIVATE_URL }}",
	};
	expect(fixture.api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec).toMatchObject({
		case: "service",
		value: { env },
	});
	expect(fixture.api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec.value?.env).toEqual(env);
	await expect.element(variables().getByText("new", { exact: true })).not.toBeInTheDocument();
	await openGroup("Source");
	await addTo("Command").click();
	await field("Command 1").fill("/serve");
	await saveAndWait();
	await openGroup("Environment");
	expect(fixture.api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec).toMatchObject({
		case: "service",
		value: { env, command: ["/serve"] },
	});
	expect(fixture.api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec.value?.env).toEqual(env);
	await value("LOG_LEVEL").fill("debug");
	for (const name of ["FEATURE_FLAGS", "SESSION_KEY", "SPLIT_URL"])
		await variables()
			.getByRole("button", { name: `Remove ${name}`, exact: true })
			.click();
	await expect.element(variables().getByRole("button", { name: "Keep FEATURE_FLAGS", exact: true })).toBeVisible();
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await saveAndWait();
	await expect.element(value("LOG_LEVEL")).toHaveValue("debug");
	expect(fixture.api.requests(DeploymentService, "createDeployment")[2]?.spec?.spec).toMatchObject({
		case: "service",
		value: { env: { LOG_LEVEL: "debug" } },
	});
	await expect.element(value("FEATURE_FLAGS")).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "createDeployment")[2]?.spec?.spec.value?.env).toEqual({
		LOG_LEVEL: "debug",
	});
	await variables().getByRole("button", { name: "Remove LOG_LEVEL", exact: true }).click();
	await saveAndWait();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(4);
	const last = fixture.api.requests(DeploymentService, "createDeployment")[3]?.spec?.spec;
	expect(last?.case === "service" ? last.value.env : undefined).toEqual({});
	await expect.element(value("LOG_LEVEL")).not.toBeInTheDocument();
	await expect.element(discard()).not.toBeInTheDocument();
});

test("restart uses the source deployment and selected environment without synthesizing a spec", async () => {
	const fixture = settingsFixture();
	await renderResource(fixture);
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await page.getByRole("menuitem", { name: "Restart", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Restart Public Shop", exact: true });
	await dialog.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [sent] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(sent).toMatchObject({ resourceId: "res-1", environmentId: "env-1", sourceDeploymentId: "dep-us-ca-1" });
	expect(sent?.spec).toBeUndefined();
	await expect.element(page.getByText("Redeploying Public Shop", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("status").filter({ hasText: "Rolling out" })).not.toBeInTheDocument();
});
