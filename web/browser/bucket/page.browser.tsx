import { clone, create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import type { UseQueryResult } from "@tanstack/react-query";
import { useState } from "react";
import { BucketCorsRuleSchema, BucketExpiryRuleSchema } from "@gen/loco/deployment/v1/bucket_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import {
	ResourceEnvironmentSchema,
	ResourceService,
	ResourceStatus,
	EnvironmentStatusSchema,
	type ListResourceOutputsResponse,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { locoYamlSnippet } from "@/lib/bucket";
import { Connection } from "@/pages/bucket/Connection";
import { renderApp } from "../fixture";
import { ADDRESS, bucketFixture, ENDPOINT, KEY_ID, NAME, REGION, renderBucket } from "./bucket-fixture";

const more = () => page.getByRole("button", { name: "More actions", exact: true });

function spyClipboard() {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	return copy;
}

test("the header shows the bucket and the facts strip its region and expiry rules", async () => {
	await renderBucket(bucketFixture());
	await expect.element(page.getByRole("heading", { name: "Uploads", level: 1 })).toBeVisible();
	await expect.element(page.getByText("Bucket", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Files people upload", { exact: true })).toBeVisible();
	await expect.element(page.getByText(ADDRESS, { exact: true }).first()).toBeVisible();
	const facts = page.elementLocator(document.querySelector("dl")!);
	await expect.element(facts.getByText(REGION, { exact: true })).toBeVisible();
	await expect.element(facts.getByText("tmp/ after 7 days", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Healthy")).not.toBeInTheDocument();
});

test("the bucket header links to and copies its address", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	const link = page.getByRole("link", { name: ADDRESS, exact: true });
	await expect.element(link).toHaveAttribute("href", ADDRESS);
	await expect.element(link).toHaveAttribute("target", "_blank");
	await page.getByRole("button", { name: "Copy bucket address", exact: true }).click();
	expect(copy).toHaveBeenCalledWith(ADDRESS);
});

test("a bucket without rules says Off", async () => {
	const fixture = bucketFixture();
	const spec = fixture.state.resource.environments[0]!.spec!.spec;
	if (spec.case !== "bucket") throw new Error("Expected bucket");
	spec.value.expiryRules = [];
	await renderBucket(fixture);
	await expect.element(page.getByText("Off", { exact: true })).toBeVisible();
});

test("connection rows list every variable, mask the secret key and copy references", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await expect.element(page.getByText(KEY_ID, { exact: true })).toBeVisible();
	await expect.element(page.getByText(ENDPOINT, { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Copy S3_FORCE_PATH_STYLE", exact: true })).toBeVisible();
	await expect.element(page.getByText("s3cr3t-value")).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Copy ${{ uploads.S3_SECRET_ACCESS_KEY }}" }).click();
	expect(copy).toHaveBeenLastCalledWith("${{ uploads.S3_SECRET_ACCESS_KEY }}");
});

test("the eye shows and hides the secret key without changing what copy copies", async () => {
	const copy = spyClipboard();
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await page.getByRole("button", { name: "Show value", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value", { exact: true })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "revealBucketKeys")).toHaveLength(1);
	await page.getByRole("button", { name: "Copy ${{ uploads.S3_SECRET_ACCESS_KEY }}" }).click();
	expect(copy).toHaveBeenLastCalledWith("${{ uploads.S3_SECRET_ACCESS_KEY }}");
	await page.getByRole("button", { name: "Hide value", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value")).not.toBeInTheDocument();
});

test("each value copies, and the secret key copies without being shown", async () => {
	const copy = spyClipboard();
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await page.getByRole("button", { name: "Copy S3_ENDPOINT", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(ENDPOINT);
	const write = vi.spyOn(navigator.clipboard, "write").mockResolvedValue();
	onTestFinished(() => {
		write.mockRestore();
	});
	await page.getByRole("button", { name: "Copy S3_SECRET_ACCESS_KEY", exact: true }).click();
	await expect
		.poll(async () => await write.mock.lastCall?.[0][0]?.getType("text/plain").then(async (blob) => await blob.text()))
		.toBe("s3cr3t-value");
	await expect.element(page.getByText("s3cr3t-value")).not.toBeInTheDocument();
	expect(fixture.api.requests(ResourceService, "revealBucketKeys")).toHaveLength(1);
});

test("Copy as loco.yaml copies the env block that references every variable", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await page.getByRole("button", { name: "Connection details", exact: true }).click();
	const details = page.getByRole("region", { name: "Connection", exact: true });
	await expect.element(details.getByRole("heading", { name: "Connection", exact: true })).toBeVisible();
	await details.getByRole("button", { name: "Copy as loco.yaml", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(locoYamlSnippet("uploads"));
	expect(copy.mock.lastCall?.[0]).toContain("      S3_SECRET_ACCESS_KEY: ${{ uploads.S3_SECRET_ACCESS_KEY }}\n");
	expect(copy.mock.lastCall?.[0]).toContain("      S3_REGION: ${{ uploads.S3_REGION }}\n");
	await expect.element(page.getByRole("button", { name: "Copied", exact: true })).toBeVisible();
});

test("the menu copies the bucket's address and its S3 endpoint", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await more().click();
	await page.getByRole("menuitem", { name: "Copy bucket address", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(ADDRESS);
	await more().click();
	await page.getByRole("menuitem", { name: "Copy S3 endpoint", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(ENDPOINT);
});

test("the connection section names the endpoint, the region and the bucket an S3 client needs", async () => {
	await renderBucket(bucketFixture());
	const connection = page.elementLocator(document.getElementById("connection")!);
	await expect.element(connection.getByText(NAME, { exact: true })).toBeVisible();
	await expect.element(connection.getByText(REGION, { exact: true })).toBeVisible();
});

test("the 30 day usage range stays selected on the resource page", async () => {
	const { router } = await renderBucket(bucketFixture(), "&range=30d");
	const range = page.getByRole("group", { name: "Time range" });
	await expect.element(range.getByRole("button", { name: "30d", exact: true })).toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("range")).toBe("30d");
});

test("an empty bucket gives the upload command for its environment", async () => {
	const fixture = bucketFixture();
	fixture.api.on(ResourceService, { listBucketObjects: () => ({ objects: [] }) });
	await renderBucket(fixture, "&browse=1");
	await expect
		.element(page.getByText("loco bucket upload uploads <file> --env production", { exact: true }))
		.toBeVisible();
});

test("a reader cannot reveal the secret key", async () => {
	const fixture = bucketFixture({ scope: Scope.READ });
	await renderBucket(fixture);
	await expect.element(page.getByRole("button", { name: "Show value", exact: true })).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Copy S3_SECRET_ACCESS_KEY", exact: true })).toBeDisabled();
	expect(fixture.api.requests(ResourceService, "revealBucketKeys")).toHaveLength(0);
});

test("a refused reveal shows the API's reason and keeps the key hidden", async () => {
	const fixture = bucketFixture();
	fixture.api.on(ResourceService, {
		revealBucketKeys: () => {
			throw new ConnectError("you need write access to reveal keys", Code.PermissionDenied);
		},
	});
	await renderBucket(fixture);
	await page.getByRole("button", { name: "Show value", exact: true }).click();
	await expect.element(page.getByText("you need write access to reveal keys", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Show value", exact: true })).toBeVisible();
});

test("rotating keys asks first and then calls the API", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	expect(fixture.api.requests(ResourceService, "rotateBucketKeys")).toHaveLength(0);
	await page.getByRole("button", { name: "Rotate keys", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "rotateBucketKeys")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "rotateBucketKeys")[0]).toMatchObject({
		resourceId: "res-1",
		environmentId: "env-1",
		revokePrevious: false,
	});
});

test("rotating keeps the old keys for 24 hours unless they are revoked now", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await expect.element(page.getByText("The old keys stop working after 24 hours", { exact: false })).toBeVisible();
	await page.getByRole("checkbox", { name: "Revoke the old keys now" }).click();
	await expect
		.element(page.getByText("The current keys and any earlier ones stop working immediately", { exact: false }))
		.toBeVisible();
	await page.getByRole("button", { name: "Rotate keys", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "rotateBucketKeys")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "rotateBucketKeys")[0]!.revokePrevious).toBe(true);
	await expect
		.element(
			page.getByText("Rotated keys. Redeploy the services and jobs that use this bucket; they fail until then.", {
				exact: false,
			}),
		)
		.toBeVisible();
});

test("rotating while the replaced keys still work needs the old keys revoked now", async () => {
	const fixture = bucketFixture({ previousKeysExpireMs: Date.now() + 3_600_000 });
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await expect.element(page.getByText("The previous keys still work until", { exact: false })).toBeVisible();
	const confirm = page.getByRole("button", { name: "Rotate keys", exact: true });
	await expect.element(confirm).toBeDisabled();
	await page.getByRole("checkbox", { name: "Revoke the old keys now" }).click();
	await confirm.click();
	await expect.poll(() => fixture.api.requests(ResourceService, "rotateBucketKeys")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "rotateBucketKeys")[0]!.revokePrevious).toBe(true);
});

test("opening the dialog asks the server again whether the replaced keys still work", async () => {
	const fixture = bucketFixture({ previousKeysExpireMs: Date.now() + 3_600_000 });
	await renderBucket(fixture);
	await expect.poll(() => fixture.api.requests(ResourceService, "listResourceOutputs").length).toBeGreaterThan(0);
	fixture.keys.previousExpireMs = Date.now() - 1000;
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Rotate keys", exact: true })).toBeEnabled();
	await expect.element(page.getByText("The previous keys still work until", { exact: false })).not.toBeInTheDocument();
});

test("rotating waits for the server to say whether the replaced keys still work", async () => {
	const fixture = bucketFixture();
	const outputs = fixture.api.hold<{ resources: { resourceId: string; resourceSlug: string }[] }>();
	fixture.api.on(ResourceService, { listResourceOutputs: async () => await outputs.response });
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	const confirm = page.getByRole("button", { name: "Rotate keys", exact: true });
	await expect.element(page.getByText("Checking whether the previous keys still work", { exact: false })).toBeVisible();
	await expect.element(confirm).toBeDisabled();
	outputs.release({ resources: [{ resourceId: "res-1", resourceSlug: "uploads" }] });
	await expect.element(confirm).toBeEnabled();
});

test("rotating without the server's answer needs the old keys revoked now", async () => {
	const fixture = bucketFixture();
	fixture.api.on(ResourceService, {
		listResourceOutputs: () => {
			throw new ConnectError("outputs are unavailable", Code.Unavailable);
		},
	});
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await expect
		.element(page.getByText("couldn't check whether the previous keys still work", { exact: false }))
		.toBeVisible();
	const confirm = page.getByRole("button", { name: "Rotate keys", exact: true });
	await expect.element(confirm).toBeDisabled();
	await page.getByRole("checkbox", { name: "Revoke the old keys now" }).click();
	await expect.element(confirm).toBeEnabled();
});

test("a replaced pair whose 24 hours have passed brings no warning", async () => {
	await renderBucket(bucketFixture({ previousKeysExpireMs: Date.now() - 60_000 }));
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Rotate keys", exact: true })).toBeVisible();
	await expect.element(page.getByText("The previous keys still work until", { exact: false })).not.toBeInTheDocument();
});

test("deleting needs the typed name", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Delete resource", exact: true }).click();
	await expect
		.element(page.getByText("Deletes the bucket and its objects in every environment", { exact: false }).first())
		.toBeVisible();
	const confirm = page.getByRole("button", { name: "Delete Uploads", exact: true });
	await expect.element(confirm).toBeDisabled();
	await page.getByRole("textbox").fill("Uploads");
	await confirm.click();
	await expect.poll(() => fixture.api.requests(ResourceService, "deleteResource")).toHaveLength(1);
	await expect.element(page.getByRole("heading", { name: "Resources destination" })).toBeVisible();
});

test("a reader cannot rotate keys or delete", async () => {
	await renderBucket(bucketFixture({ scope: Scope.READ }));
	await more().click();
	await expect
		.element(page.getByRole("menuitem", { name: "Rotate keys", exact: true }))
		.toHaveAttribute("aria-disabled", "true");
	await expect
		.element(page.getByRole("menuitem", { name: "Delete resource", exact: true }))
		.toHaveAttribute("aria-disabled", "true");
});

test("a failing bucket shows its status and the message", async () => {
	const fixture = bucketFixture();
	fixture.state.resource.environmentStatuses = [
		create(EnvironmentStatusSchema, {
			environmentId: "env-1",
			environmentSlug: "production",
			status: ResourceStatus.DEGRADED,
			regions: [{ region: REGION, status: ResourceStatus.DEGRADED, message: "The storage server is not answering." }],
		}),
	];
	await renderBucket(fixture);
	await expect.element(page.getByText("Degraded", { exact: true })).toBeVisible();
	await expect.element(page.getByText("The storage server is not answering.", { exact: true })).toBeVisible();
});

test("settings save edited and added rules with the bucket's own region and revision", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await expect.element(page.getByText("Deletes objects under tmp/ 7 days after they were written.")).toBeVisible();
	await page.getByLabelText("Days").first().fill("14");
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await page.getByLabelText("Folder").nth(1).fill("exports");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0]!;
	expect(request.environmentId).toBe("env-1");
	expect(request.revision).toBe(3n);
	expect(request.name).toBeUndefined();
	expect(request.bucketExpiryRules?.rules.map((r) => [r.prefix, r.days])).toEqual([
		["tmp/", 14],
		["exports/", 30],
	]);
});

/** Saves a second expiry rule, for logs/, the way another person's page would. */
function someoneAddsRule(fixture: ReturnType<typeof bucketFixture>) {
	const environment = fixture.state.resource.environments[0]!;
	if (environment.spec?.spec.case !== "bucket") throw new Error("Expected bucket");
	environment.spec.spec.value.expiryRules.push(create(BucketExpiryRuleSchema, { prefix: "logs/", days: 30 }));
	environment.revision += 1n;
}

test("a rule someone else adds during an edit stays, and the edit is asked for again", async () => {
	const fixture = bucketFixture();
	const { queryClient } = await renderBucket(fixture, "&tab=settings");
	await page.getByRole("textbox", { name: "Description", exact: true }).fill("Shared files");
	await page.getByLabelText("Days").first().fill("14");
	someoneAddsRule(fixture);
	await queryClient.refetchQueries();
	const save = page.getByRole("button", { name: "Save", exact: true });
	await save.click();
	await expect.element(page.getByText("Uploads changed since you opened it", { exact: true })).toBeVisible();
	await expect.element(page.getByText("current values: Expire objects.", { exact: false })).toBeVisible();
	await expect.element(page.getByLabelText("Folder").nth(1)).toHaveValue("logs/");
	await expect.element(page.getByLabelText("Days").first()).toHaveValue("7");
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);

	await page.getByLabelText("Days").first().fill("14");
	await save.click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0]!;
	expect(request.description).toBe("Shared files");
	expect(request.revision).toBe(4n);
	expect(request.bucketExpiryRules?.rules.map((r) => [r.prefix, r.days])).toEqual([
		["tmp/", 14],
		["logs/", 30],
	]);
});

test("a rule someone else adds while the delete question is open stays", async () => {
	const fixture = bucketFixture();
	const { queryClient } = await renderBucket(fixture, "&tab=settings");
	await page.getByLabelText("Days").first().fill("3");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toBeVisible();
	someoneAddsRule(fixture);
	await queryClient.refetchQueries();
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(page.getByText("Uploads changed since you opened it", { exact: true })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("lengthening a rule or removing one saves without asking", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByLabelText("Days").first().fill("14");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});

test("a rule that deletes sooner names what goes and waits for a yes", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByLabelText("Days").first().fill("1");
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await page.getByLabelText("Folder").nth(1).fill("exports");
	await page.getByLabelText("Days").nth(1).fill("3");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog.getByText("Delete objects sooner?")).toBeVisible();
	await expect.element(dialog.getByText("Deletes the objects under tmp/ older than 1 day.")).toBeVisible();
	await expect.element(dialog.getByText("Deletes the objects under exports/ older than 3 days.")).toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
});

test("a rule for every object deletes everything older than it", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await page.getByLabelText("Days").nth(1).fill("5");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect
		.element(page.getByRole("alertdialog").getByText("Deletes every object older than 5 days."))
		.toBeVisible();
});

test("removing the last rule saves an empty list", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByRole("button", { name: "Remove rule for tmp/", exact: true }).click();
	await expect.element(page.getByText("No rules. Objects are kept until you delete them.")).toBeVisible();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]!.bucketExpiryRules?.rules).toEqual([]);
});

test("a rule with no days or a folder another rule covers blocks saving", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByLabelText("Days").first().fill("");
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
	await page.getByLabelText("Days").first().fill("7");
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await page.getByLabelText("Folder").nth(1).fill("tmp");
	await expect.element(page.getByText("Another rule covers this folder.").first()).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("an origin alone lets a website use the bucket, with the API's defaults for the rest", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await expect
		.element(page.getByText("No CORS rules. Browsers block every website from using this bucket."))
		.toBeVisible();
	await page.getByRole("button", { name: "Add CORS rule", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
	await expect.element(page.getByLabelText("Request headers")).not.toBeInTheDocument();
	await page.getByLabelText("Allowed origins").fill("https://app.example.com/");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0]!;
	expect([request.environmentId, request.revision]).toEqual(["env-1", 3n]);
	expect(request.bucketExpiryRules).toBeUndefined();
	const [rule] = request.bucketCorsRules!.rules;
	expect(rule).toMatchObject({
		origins: ["https://app.example.com"],
		methods: ["GET", "HEAD", "PUT", "POST"],
		requestHeaders: ["*"],
		exposedHeaders: ["ETag"],
		maxAgeSeconds: 3600,
	});
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByLabelText("Allowed origins")).toHaveValue("https://app.example.com");
	await page.getByRole("button", { name: "Remove CORS rule https://app.example.com", exact: true }).click();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(2);
	expect(fixture.api.requests(ResourceService, "updateResource")[1]!.bucketCorsRules?.rules).toEqual([]);
});

test("a rule without an origin says so in the save bar, and in the field once it was edited", async () => {
	await renderBucket(bucketFixture(), "&tab=settings");
	await page.getByRole("button", { name: "Add CORS rule", exact: true }).click();
	const missing = page.getByText("Enter an origin such as https://app.example.com.");
	await expect.element(missing).not.toBeInTheDocument();
	const save = page.getByRole("button", { name: "Save", exact: true });
	await page.elementLocator(save.element().parentElement!).hover();
	await expect.element(page.getByText("Enter an origin for each CORS rule, or remove the rule.")).toBeVisible();
	await page.getByLabelText("Allowed origins").fill("https://app.example.com");
	await page.getByLabelText("Allowed origins").fill("");
	await expect.element(missing).toBeVisible();
});

test("removing a CORS rule leaves the next one as it was", async () => {
	await renderBucket(bucketFixture(), "&tab=settings");
	const add = page.getByRole("button", { name: "Add CORS rule", exact: true });
	await add.click();
	await add.click();
	const first = page.getByLabelText("Allowed origins").first();
	await first.fill("https://app.example.com");
	await first.fill("");
	const missing = page.getByText("Enter an origin such as https://app.example.com.");
	await expect.element(missing).toBeVisible();
	await page
		.getByRole("button", { name: /^Methods, headers and max age/ })
		.first()
		.click();
	await expect.element(page.getByLabelText("Request headers")).toBeVisible();
	await page.getByRole("button", { name: "Remove CORS rule", exact: true }).first().click();
	await expect.element(page.getByLabelText("Allowed origins")).toHaveValue("");
	await expect.element(missing).not.toBeInTheDocument();
	await expect.element(page.getByLabelText("Request headers")).not.toBeInTheDocument();
});

test("a bucket with ten CORS rules takes no more", async () => {
	const fixture = bucketFixture();
	const config = fixture.state.resource.environments[0]!.spec!.spec;
	if (config.case !== "bucket") throw new Error("the fixture holds a bucket");
	config.value.corsRules = Array.from({ length: 10 }, (_, i) =>
		create(BucketCorsRuleSchema, { origins: [`https://a${i}.test`], methods: ["GET", "DELETE"], maxAgeSeconds: 60 }),
	);
	await renderBucket(fixture, "&tab=settings");
	await expect.element(page.getByRole("button", { name: "Add CORS rule", exact: true })).toBeDisabled();
	await expect.element(page.getByText("A bucket holds at most 10 CORS rules.")).toBeVisible();
	await expect.element(page.getByText("GET DELETE", { exact: true }).first()).toBeVisible();
});

test("methods, headers and max age change behind their own row, and a wrong one blocks saving", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByRole("button", { name: "Add CORS rule", exact: true }).click();
	await page.getByLabelText("Allowed origins").fill("app.example.com");
	await expect
		.element(page.getByText("Use origins such as https://app.example.com, with no path and at most one *."))
		.toBeVisible();
	await page.getByLabelText("Allowed origins").fill("https://*.example.com, http://localhost:3000");
	await page.getByRole("button", { name: /^Methods, headers and max age/ }).click();
	await page.getByRole("button", { name: "POST", exact: true }).click();
	await page.getByRole("button", { name: "DELETE", exact: true }).click();
	await page.getByLabelText("Request headers").fill("x-amz-*");
	await expect.element(page.getByText("Use header names such as content-type, or * for any header.")).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
	await page.getByLabelText("Request headers").fill("content-type");
	await page.getByRole("textbox", { name: "Max age" }).fill("60");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]!.bucketCorsRules?.rules[0]).toMatchObject({
		origins: ["https://*.example.com", "http://localhost:3000"],
		methods: ["GET", "HEAD", "PUT", "DELETE"],
		requestHeaders: ["content-type"],
		maxAgeSeconds: 60,
	});
});

test("renaming saves the name and leaves the bucket configuration alone", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByLabelText("Name", { exact: true }).fill("Media");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0]!;
	expect(request.name).toBe("Media");
	expect(request.bucketExpiryRules).toBeUndefined();
});

test("the danger zone lists Rotate keys above Delete and the region is read only", async () => {
	await renderBucket(bucketFixture(), "&tab=settings");
	const rotate = page.getByText("Creates new access keys.", { exact: false }).element();
	const remove = page
		.getByText("Deletes the bucket and its objects in every environment", { exact: false })
		.first()
		.element();
	expect(rotate.compareDocumentPosition(remove) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	await expect.element(page.getByText("Last rotated", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("textbox", { name: "Region" })).not.toBeInTheDocument();
});

test("a reader sees settings without a save bar and with the danger buttons off", async () => {
	await renderBucket(bucketFixture({ scope: Scope.READ }), "&tab=settings");
	await expect.element(page.getByLabelText("Name", { exact: true })).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Add rule", exact: true })).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Rotate keys", exact: true })).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Delete resource", exact: true })).toBeDisabled();
});

test("the overview shows what the bucket stores", async () => {
	await renderBucket(bucketFixture());
	await expect.element(page.getByText(/3 GiB stored/)).toBeVisible();
	await expect.element(page.getByText("1,200 objects")).toBeVisible();
});

test("a bucket in a full organization stays healthy and says uploads are paused", async () => {
	await renderBucket(bucketFixture({ orgFull: true }));
	const note = page.getByRole("note").filter({ hasText: "Uploads are paused" });
	await expect.element(note).toBeVisible();
	await expect
		.element(note.getByText("Your organization reached its bucket storage limit", { exact: false }))
		.toBeVisible();
	await expect.element(note.getByText("Delete objects, or ask for a higher limit.", { exact: false })).toBeVisible();
	await expect.element(page.getByText("Healthy", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
});

test("a caller with a scope on the workspace alone sees the uploads note", async () => {
	const fixture = bucketFixture({ orgFull: true });
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ entityType: EntityType.WORKSPACE, entityId: "ws-1", scope: Scope.READ }] }),
	});
	await renderBucket(fixture);
	await expect.element(page.getByRole("note").filter({ hasText: "Uploads are paused" })).toBeVisible();
});

test("a caller with a scope on the bucket alone sees the uploads note", async () => {
	const fixture = bucketFixture({ orgFull: true });
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ entityType: EntityType.RESOURCE, entityId: "res-1", scope: Scope.READ }] }),
	});
	await renderBucket(fixture);
	await expect.element(page.getByRole("note").filter({ hasText: "Uploads are paused" })).toBeVisible();
});

test("a bucket in an organization under its limit shows no uploads note", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await expect.element(page.getByText(/3 GiB stored/)).toBeVisible();
	await expect.poll(() => fixture.api.requests(OrgService, "getOrgLimits").length).toBeGreaterThan(0);
	await expect.element(page.getByText("Uploads are paused")).not.toBeInTheDocument();
});

test("an empty bucket with no usage yet shows no size", async () => {
	await renderBucket(bucketFixture({ stored: null }));
	await expect.element(page.getByText("No size reported yet")).toBeVisible();
});

test("an environment without the bucket says so instead of reading usage that does not exist", async () => {
	const fixture = bucketFixture();
	fixture.state.resource.environments = [];
	fixture.state.resource.environmentStatuses = [];
	await renderBucket(fixture);
	await expect.element(page.getByText("Not in this environment")).toBeVisible();
	expect(fixture.api.requests(ObservabilityService, "queryMetrics")).toHaveLength(0);
	await expect.element(page.getByText("Usage", { exact: true })).not.toBeInTheDocument();
});

test("rotating keys hides a revealed secret key", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await page.getByRole("button", { name: "Show value", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value", { exact: true })).toBeVisible();
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await page.getByRole("button", { name: "Rotate keys", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "rotateBucketKeys")).toHaveLength(1);
	await expect.element(page.getByText("s3cr3t-value")).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Show value", exact: true })).toBeVisible();
});

test("a bucket whose keys are not made yet says when they appear", async () => {
	const fixture = bucketFixture();
	fixture.api.on(ResourceService, {
		listResourceOutputs: () => ({ resources: [{ resourceId: "res-1", resourceSlug: "uploads", outputs: [] }] }),
	});
	await renderBucket(fixture);
	await expect.element(page.getByText("The keys appear once the bucket is ready.")).toBeVisible();
});

test("a one day rule reads in the singular", async () => {
	const fixture = bucketFixture();
	const spec = fixture.state.resource.environments[0]!.spec!.spec;
	if (spec.case !== "bucket") throw new Error("Expected bucket");
	spec.value.expiryRules = [create(BucketExpiryRuleSchema, { prefix: "tmp/", days: 1 })];
	await renderBucket(fixture, "&tab=settings");
	await expect.element(page.getByText("Deletes objects under tmp/ 1 day after they were written.")).toBeVisible();
});

function ConnectionInEnvironments({ resource }: { resource: Resource }) {
	const [environmentId, setEnvironmentId] = useState("env-1");
	const query = {
		data: {
			resources: [
				{
					resourceId: resource.id,
					outputs: [{ key: "S3_SECRET_ACCESS_KEY", value: "", builtIn: true, secret: true }],
					keysCreatedAt: timestampFromMs(1000),
				},
			],
		},
		error: null,
		isPending: false,
		isSuccess: true,
		refetch: vi.fn(),
	} as unknown as UseQueryResult<ListResourceOutputsResponse, ConnectError>;
	return (
		<>
			<button
				type="button"
				onClick={() => {
					setEnvironmentId("env-2");
				}}
			>
				Switch environment
			</button>
			<Connection resource={resource} environmentId={environmentId} canWrite query={query} />
		</>
	);
}

test("a revealed secret key never shows under another environment", async () => {
	const fixture = bucketFixture();
	await renderApp(<ConnectionInEnvironments resource={fixture.state.resource} />, { api: fixture.api });
	await page.getByRole("button", { name: "Show value", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Switch environment", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value")).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Show value", exact: true })).toBeVisible();
});

test("switching environment asks before it discards an edit", async () => {
	const fixture = bucketFixture();
	const { resource } = fixture.state;
	resource.environments.push(clone(ResourceEnvironmentSchema, resource.environments[0]!));
	resource.environments[1]!.environmentId = "env-2";
	resource.environmentStatuses.push(clone(EnvironmentStatusSchema, resource.environmentStatuses[0]!));
	resource.environmentStatuses[1]!.environmentId = "env-2";
	fixture.api.on(EnvironmentService, {
		listEnvironments: () => ({
			environments: ["production", "staging"].map((name, i) => ({
				id: `env-${i + 1}`,
				workspaceId: "ws-1",
				slug: name,
				name,
			})),
		}),
	});
	await renderBucket(fixture, "&tab=settings");
	const open = async (name: string) => {
		await page.getByTitle("Switch environment", { exact: true }).click();
		await page.getByRole("menuitem", { name, exact: true }).click();
	};
	const shows = async (name: string) => {
		await expect.element(page.getByText(`Settings for Uploads in ${name}`, { exact: true })).toBeVisible();
		await expect.element(page.getByLabelText("Days").first()).toHaveValue("7");
	};
	await shows("production");
	await open("staging");
	await shows("staging");
	await open("production");
	await shows("production");
	await page.getByLabelText("Days").first().fill("14");
	await open("staging");
	const question = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
	await question.getByRole("button", { name: "Keep editing", exact: true }).click();
	await expect.element(page.getByText("Settings for Uploads in production", { exact: true })).toBeVisible();
	await expect.element(page.getByLabelText("Days").first()).toHaveValue("14");
	expect(new URLSearchParams(location.search).get("env")).toBe("production");
	expect(localStorage.getItem("loco:env:v1:ws-1")).toContain("production");
	await open("staging");
	await question.getByRole("button", { name: "Discard changes", exact: true }).click();
	await shows("staging");
	await expect.poll(() => localStorage.getItem("loco:env:v1:ws-1")).toContain("staging");
});
