import { create } from "@bufbuild/protobuf";
import { ResourceService, ResourceStatus, EnvironmentStatusSchema } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { locoYamlSnippet } from "@/lib/bucket";
import { bucketFixture, ENDPOINT, KEY_ID, REGION, renderBucket } from "./bucket-fixture";

vi.mock("@/pages/bucket/fetch-secret-key", () => ({
	fetchSecretKey: vi.fn(async () => await Promise.resolve("s3cr3t-value")),
}));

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
	const facts = page.elementLocator(document.querySelector("dl")!);
	await expect.element(facts.getByText(REGION, { exact: true })).toBeVisible();
	await expect.element(facts.getByText("tmp/ after 7 days", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Healthy")).not.toBeInTheDocument();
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
	await renderBucket(bucketFixture());
	await page.getByRole("button", { name: "Show value", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Copy ${{ uploads.S3_SECRET_ACCESS_KEY }}" }).click();
	expect(copy).toHaveBeenLastCalledWith("${{ uploads.S3_SECRET_ACCESS_KEY }}");
	await page.getByRole("button", { name: "Hide value", exact: true }).click();
	await expect.element(page.getByText("s3cr3t-value")).not.toBeInTheDocument();
});

test("Copy as loco.yaml copies the env block that references every variable", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await page.getByRole("button", { name: "Copy as loco.yaml", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(locoYamlSnippet("uploads"));
	expect(copy.mock.lastCall?.[0]).toContain("      AWS_SECRET_ACCESS_KEY: ${{ uploads.S3_SECRET_ACCESS_KEY }}\n");
	await expect.element(page.getByRole("button", { name: "Copied", exact: true })).toBeVisible();
});

test("Copy S3 endpoint copies the bucket's own endpoint", async () => {
	const copy = spyClipboard();
	await renderBucket(bucketFixture());
	await more().click();
	await page.getByRole("menuitem", { name: "Copy S3 endpoint", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(ENDPOINT);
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
	});
});

test("deleting needs the typed name", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture);
	await more().click();
	await page.getByRole("menuitem", { name: "Delete resource", exact: true }).click();
	await expect.element(page.getByText("Deletes the bucket and its objects.", { exact: true })).toBeVisible();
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
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const request = fixture.api.requests(ResourceService, "updateResource")[0]!;
	expect(request.environmentId).toBe("env-1");
	expect(request.revision).toBe(3n);
	expect(request.name).toBeUndefined();
	expect(request.bucket?.region).toBe(REGION);
	expect(request.bucket?.expiryRules.map((r) => [r.prefix, r.days])).toEqual([
		["tmp/", 14],
		["exports/", 30],
	]);
});

test("removing the last rule saves an empty list", async () => {
	const fixture = bucketFixture();
	await renderBucket(fixture, "&tab=settings");
	await page.getByRole("button", { name: "Remove rule for tmp/", exact: true }).click();
	await expect.element(page.getByText("No rules. Objects stay until something deletes them.")).toBeVisible();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]!.bucket?.expiryRules).toEqual([]);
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
	expect(request.bucket).toBeUndefined();
});

test("the danger zone lists Rotate keys above Delete and the region is read only", async () => {
	await renderBucket(bucketFixture(), "&tab=settings");
	const rotate = page.getByText("Makes a new key pair.", { exact: false }).element();
	const remove = page.getByText("Deletes the bucket and its objects.", { exact: true }).element();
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
