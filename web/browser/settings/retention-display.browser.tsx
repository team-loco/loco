import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrganizationSchema, OrgLimitsSchema, OrgService } from "@gen/loco/org/v1/org_pb";
import { LimitsSection } from "@/pages/settings/LimitsSection";
import { FakeApi, renderApp } from "../fixture";

for (const narrow of [false, true]) {
	test(`install retention is readable with cleanup disabled (${narrow ? "phone" : "desktop"})`, async () => {
		await page.viewport(narrow ? 390 : 1280, narrow ? 844 : 900);
		const api: FakeApi = new FakeApi()
			.on(ConfigService, {
				getConfig: () => ({ historyRetention: { buildImagesPerResource: 0, events: { seconds: 7776000n } } }),
			})
			.on(OrgService, { listOrgPeople: () => ({}) });
		await renderApp(
			<LimitsSection
				org={create(OrganizationSchema, { id: "org-1" })}
				limits={create(OrgLimitsSchema, { limits: { expiredTokenRetentionDays: 30 } })}
				workspaceCount={0}
				memberCount={1}
				workspace={undefined}
			/>,
			{ api },
		);
		const images = page.getByRole("row").filter({ has: page.getByRole("cell", { name: "Build images", exact: true }) });
		const events = page
			.getByRole("row")
			.filter({ has: page.getByRole("cell", { name: "Events and webhook deliveries", exact: true }) });
		const tokens = page
			.getByRole("row")
			.filter({ has: page.getByRole("cell", { name: "Expired API tokens", exact: true }) });
		await expect.element(images.getByRole("cell").last()).toHaveTextContent("Cleanup disabled");
		await expect.element(events.getByRole("cell").last()).toHaveTextContent("90 days");
		await expect.element(tokens.getByRole("cell").last()).toHaveTextContent("30 days");
		await expect.element(images.getByText("Raised", { exact: true })).not.toBeInTheDocument();
		if (narrow) {
			const value = events.getByRole("cell").last().element();
			value.scrollIntoView();
			await expect.element(events.getByRole("cell").last()).toBeInViewport();
			const scroller = value.closest('[data-slot="data-table"]');
			expect(scroller?.scrollLeft).toBeGreaterThan(0);
			const bounds = value.getBoundingClientRect();
			expect(bounds.right).toBeLessThanOrEqual(window.innerWidth);
			expect(bounds.left).toBeGreaterThanOrEqual(0);
		}
	});
}

test("custom image counts and fractional retention days display without an override marker", async () => {
	const api: FakeApi = new FakeApi()
		.on(ConfigService, {
			getConfig: () => ({ historyRetention: { buildImagesPerResource: 7, events: { seconds: 129600n } } }),
		})
		.on(OrgService, { listOrgPeople: () => ({}) });
	await renderApp(
		<LimitsSection
			org={create(OrganizationSchema, { id: "org-1" })}
			limits={undefined}
			workspaceCount={0}
			memberCount={1}
			workspace={undefined}
		/>,
		{ api },
	);
	await expect
		.element(
			page
				.getByRole("row")
				.filter({ has: page.getByRole("cell", { name: "Build images", exact: true }) })
				.getByRole("cell")
				.last(),
		)
		.toHaveTextContent("7");
	await expect
		.element(
			page
				.getByRole("row")
				.filter({ has: page.getByRole("cell", { name: "Events and webhook deliveries", exact: true }) })
				.getByRole("cell")
				.last(),
		)
		.toHaveTextContent("1.5 days");
});
