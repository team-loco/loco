import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import type { UseQueryResult } from "@tanstack/react-query";
import { useState } from "react";
import { BucketExpiryRuleSchema } from "@gen/loco/deployment/v1/bucket_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import {
	ProblemSeverity,
	ResourceService,
	ResourceStatus,
	EnvironmentStatusSchema,
	type ListResourceOutputsResponse,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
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

test("connection rows list the five variables, mask the secret key and copy references", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await expect.element(page.getByText(KEY_ID, { exact: true })).toBeVisible();
	await expect.element(page.getByText(ENDPOINT, { exact: true })).toBeVisible();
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

test("Copy as loco.yaml copies the env block that references every variable", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await page.getByRole("button", { name: "Connection details", exact: true }).click();
	const details = page.getByRole("region", { name: "Connection details", exact: true });
	await expect.element(details.getByRole("heading", { name: "Connection details", exact: true })).toBeVisible();
	await details.getByRole("button", { name: "Copy as loco.yaml", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(locoYamlSnippet("uploads"));
	expect(copy.mock.lastCall?.[0]).toContain("      S3_SECRET_ACCESS_KEY: ${{ uploads.S3_SECRET_ACCESS_KEY }}\n");
	expect(copy.mock.lastCall?.[0]).toContain("      S3_REGION: ${{ uploads.S3_REGION }}\n");
	await expect.element(page.getByRole("button", { name: "Copied", exact: true })).toBeVisible();
});

test("the menu copies the bucket's virtual-hosted address and the region's S3 endpoint", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await more().click();
	await page.getByRole("menuitem", { name: "Copy bucket address", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(ADDRESS);
	await more().click();
	await page.getByRole("menuitem", { name: "Copy S3 endpoint", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(ENDPOINT);
});

test("the connection section names the endpoint, the region and the bucket an S3 client needs, and the address", async () => {
	await renderBucket(bucketFixture());
	const connection = page.elementLocator(document.getElementById("connection")!);
	await expect.element(connection.getByText(ADDRESS, { exact: true })).toBeVisible();
	await expect.element(connection.getByText(NAME, { exact: true })).toBeVisible();
	await expect.element(connection.getByText(REGION, { exact: true })).toBeVisible();
});

test("the 30 day usage range stays selected on the resource page", async () => {
	const { router } = await renderBucket(bucketFixture(), "&range=30d");
	const range = page.getByRole("group", { name: "Time range" });
	await expect.element(range.getByRole("button", { name: "30d", exact: true })).toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("range")).toBe("30d");
});

test("a reader cannot reveal the secret key", async () => {
	const fixture = bucketFixture({ scope: Scope.READ });
	await renderBucket(fixture);
	await expect.element(page.getByRole("button", { name: "Show value", exact: true })).toBeDisabled();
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
	await expect
		.element(page.getByText("The keys this replaces stop working after 24 hours", { exact: false }))
		.toBeVisible();
	await page.getByRole("checkbox", { name: "Revoke the old keys now" }).click();
	await expect.element(page.getByText("The keys in use now stop working immediately", { exact: false })).toBeVisible();
	await page.getByRole("button", { name: "Rotate keys", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "rotateBucketKeys")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "rotateBucketKeys")[0]!.revokePrevious).toBe(true);
	await expect.element(page.getByText("Rotated keys. The old keys stopped working;", { exact: false })).toBeVisible();
});

test("rotating while the replaced keys still work needs the old keys revoked now", async () => {
	const fixture = bucketFixture({ previousKeysExpireMs: Date.now() + 3_600_000 });
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	await expect
		.element(page.getByText("The keys the last rotation replaced still work until", { exact: false }))
		.toBeVisible();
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
	await expect
		.element(page.getByText("The keys the last rotation replaced still work until", { exact: false }))
		.not.toBeInTheDocument();
});

test("rotating waits for the server to say whether the replaced keys still work", async () => {
	const fixture = bucketFixture();
	const outputs = fixture.api.hold<{ resources: { resourceId: string; resourceSlug: string }[] }>();
	fixture.api.on(ResourceService, { listResourceOutputs: async () => await outputs.response });
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Rotate keys", exact: true }).click();
	const confirm = page.getByRole("button", { name: "Rotate keys", exact: true });
	await expect
		.element(page.getByText("Checking whether the keys the last rotation replaced still work", { exact: false }))
		.toBeVisible();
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
		.element(page.getByText("couldn't check whether the keys the last rotation replaced still work", { exact: false }))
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
	await expect
		.element(page.getByText("The keys the last rotation replaced still work until", { exact: false }))
		.not.toBeInTheDocument();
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

test("a healthy bucket shows the warning its region reports", async () => {
	const fixture = bucketFixture();
	fixture.state.resource.environmentStatuses = [
		create(EnvironmentStatusSchema, {
			environmentId: "env-1",
			environmentSlug: "production",
			status: ResourceStatus.HEALTHY,
			regions: [
				{
					region: REGION,
					status: ResourceStatus.HEALTHY,
					problemSeverity: ProblemSeverity.WARNING,
					message: "Writes are paused because the bucket is over its size limit.",
					detail: "The bucket stores its limit of 1Gi or more.",
				},
			],
		}),
	];
	await renderBucket(fixture);
	const notice = page.getByRole("note").filter({ hasText: "Writes are paused" });
	await expect.element(notice).toBeVisible();
	await expect.element(notice.getByText("The bucket stores its limit of 1Gi or more.")).toBeVisible();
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
	await expect.element(page.getByText("No rules. Objects stay until something deletes them.")).toBeVisible();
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
	const rotate = page.getByText("Makes a new key pair.", { exact: false }).element();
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

const sizeField = () => page.getByRole("textbox", { name: "Limit", exact: true });

test("the size limit saves through UpdateResource in bytes with the revision", async () => {
	const fixture = bucketFixture();
	fixture.state.deployments = [];
	await renderBucket(fixture, "&tab=settings");
	await expect.element(sizeField()).toHaveValue("");
	await expect
		.element(
			page.getByText("no limit of its own; only its organization's bucket storage limit applies", { exact: false }),
		)
		.toBeVisible();
	await sizeField().fill("10Gi");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0]!;
	expect(request).toMatchObject({ environmentId: "env-1", revision: 3n, bucketMaxSizeBytes: 10n * 2n ** 30n });
	expect(request.bucketExpiryRules).toBeUndefined();
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});

test("a limit that is not a size blocks saving", async () => {
	const fixture = bucketFixture({ maxSizeBytes: 10n * 2n ** 30n });
	await renderBucket(fixture, "&tab=settings");
	await expect.element(sizeField()).toHaveValue("10Gi");
	await sizeField().fill("10GB");
	await expect
		.element(page.getByText("Use a whole number with Mi, Gi or Ti, such as 500Mi, 10Gi or 2Ti."))
		.toBeVisible();
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("an emptied limit removes the bucket's own", async () => {
	const fixture = bucketFixture({ maxSizeBytes: 10n * 2n ** 30n });
	await renderBucket(fixture, "&tab=settings");
	await sizeField().fill("");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]).toMatchObject({
		environmentId: "env-1",
		revision: 3n,
		bucketMaxSizeBytes: 0n,
	});
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
	await expect
		.element(
			page.getByText("no limit of its own; only its organization's bucket storage limit applies", { exact: false }),
		)
		.toBeVisible();
});

test("a limit equal to what is stored warns that writes will be refused", async () => {
	const fixture = bucketFixture({ maxSizeBytes: 10n * 2n ** 30n });
	await renderBucket(fixture, "&tab=settings");
	await sizeField().fill("3Gi");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog.getByText("Save a limit at or below what is stored?")).toBeVisible();
	await expect
		.element(
			dialog.getByText("The bucket holds 3 GiB, at or over the new limit of 3 GiB. Writes are refused", {
				exact: false,
			}),
		)
		.toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]!.bucketMaxSizeBytes).toBe(3n * 2n ** 30n);
});

test("a limit above what is stored saves without asking", async () => {
	const fixture = bucketFixture({ maxSizeBytes: 10n * 2n ** 30n });
	await renderBucket(fixture, "&tab=settings");
	await sizeField().fill("4Gi");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});

test("a bucket with no usage yet lowers its limit without a warning", async () => {
	const fixture = bucketFixture({ maxSizeBytes: 10n * 2n ** 30n, stored: null });
	await renderBucket(fixture, "&tab=settings");
	await sizeField().fill("1Gi");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});

test("the overview shows what a bucket without a limit of its own stores, with no meter", async () => {
	const fixture = bucketFixture();
	fixture.state.deployments = [];
	await renderBucket(fixture);
	await expect.element(page.getByText(/3 GiB stored/)).toBeVisible();
	await expect.element(page.getByText("1,200 objects")).toBeVisible();
	await expect.element(page.getByText(" of ", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByRole("progressbar", { name: "Storage used" })).not.toBeInTheDocument();
});

test("the overview shows what is stored against the bucket's own limit", async () => {
	await renderBucket(bucketFixture({ maxSizeBytes: 10n * 2n ** 30n }));
	await expect.element(page.getByText("of 10 GiB", { exact: false })).toBeVisible();
	await expect.element(page.getByText(/3 GiB stored/)).toBeVisible();
	await expect.element(page.getByRole("progressbar", { name: "Storage used" })).toBeVisible();
});

test("a full bucket says writes are refused", async () => {
	await renderBucket(bucketFixture({ maxSizeBytes: 3n * 2n ** 30n }));
	await expect
		.element(page.getByText("The bucket is full. Writes are refused until objects are deleted."))
		.toBeVisible();
});

test("an empty bucket with no usage yet shows no size", async () => {
	await renderBucket(bucketFixture({ stored: null }));
	await expect.element(page.getByText("No size reported yet")).toBeVisible();
	await expect.element(page.getByRole("progressbar")).not.toBeInTheDocument();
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

test("a size limit typed as the bytes it already holds is no edit, and zero is no size", async () => {
	const fixture = bucketFixture({ maxSizeBytes: 10n * 2n ** 30n });
	await renderBucket(fixture, "&tab=settings");
	await page.getByRole("textbox", { name: "Limit", exact: true }).fill("10240Mi");
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).not.toBeInTheDocument();
	await page.getByRole("textbox", { name: "Limit", exact: true }).fill("0Gi");
	await expect
		.element(page.getByText("Use a whole number with Mi, Gi or Ti, such as 500Mi, 10Gi or 2Ti."))
		.toBeVisible();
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
