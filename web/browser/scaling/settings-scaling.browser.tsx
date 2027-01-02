import { create } from "@bufbuild/protobuf";
import { useState } from "react";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { ConfigService, DefaultServiceConfigSchema } from "@gen/loco/config/v1/config_pb";
import { DeploymentSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema } from "@gen/loco/resource/v1/resource_pb";
import type { RegionView } from "@/pages/resource/model";
import { baseline, type SettingsDraft } from "@/pages/resource/settings-draft";
import { SettingsView } from "@/pages/resource/SettingsView";

import { FakeApi, renderApp } from "../fixture";

const REGIONS = ["us-west", "us-east"];

function runningIn(name: string): RegionView {
	const deployment = create(DeploymentSchema, {
		id: `dep-${name}`,
		resourceId: "res-1",
		environmentId: "env-1",
		placements: [{ region: name, live: true }],
		spec: {
			spec: {
				case: "service",
				value: {
					build: { type: "image", image: "registry.example.com/acme/web:1" },
					port: 8080,
					observability: { injectOtel: true, traceSampling: 100 },
					regions: { [name]: { cpu: "0.25", memory: "256Mi", minReplicas: 1, maxReplicas: 1 } },
				},
			},
		},
	});
	return {
		name,
		status: undefined,
		history: [deployment],
		current: deployment,
		serving: deployment,
		lastGood: deployment,
	};
}

const regions = REGIONS.map(runningIn);
const base = baseline(
	"web",
	"web",
	"",
	regions,
	REGIONS,
	false,
	create(DefaultServiceConfigSchema, { cpu: "0.25", memory: "256Mi", minReplicas: 1, maxReplicas: 1, cpuTarget: 70 }),
	undefined,
);

// The resource page owns the draft in `useState` and hands `setDraft` to SettingsView, which merges each change.
function SettingsPage({ onSave }: { onSave: (draft: SettingsDraft) => void }) {
	const [draft, setDraft] = useState<SettingsDraft>({});
	return (
		<SettingsView
			resource={create(ResourceSchema, { id: "res-1", workspaceId: "ws-1", slug: "web", name: "web" })}
			secretsNotice={null}
			refusedFolder={null}
			leftover={null}
			environmentId="env-1"
			regions={regions}
			draft={draft}
			base={base}
			focus="scaling"
			canWrite
			canDelete
			canReadWorkspace={false}
			onDraft={setDraft}
			onBack={() => undefined}
			onDelete={() => undefined}
			onSaved={() => undefined}
			saving={false}
			onSave={async (saved) => {
				onSave(saved);
				await Promise.resolve();
				return {};
			}}
		/>
	);
}

test("turning on autoscaling right after increasing replicas keeps the increase in every region it saves", async () => {
	const api = new FakeApi().on(ConfigService, {
		getConfig: () => ({ sizeLimits: { minReplicas: 1, maxReplicas: 10 } }),
	});
	let saved: SettingsDraft = {};
	await renderApp(
		<SettingsPage
			onSave={(draft) => {
				saved = draft;
			}}
		/>,
		{ api },
	);
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await page.getByRole("switch", { name: "Autoscaling", exact: true }).click();
	await expect
		.element(page.getByRole("group", { name: "Minimum replicas" }).getByText("2", { exact: true }))
		.toBeVisible();
	await expect
		.element(page.getByRole("group", { name: "Maximum replicas" }).getByText("3", { exact: true }))
		.toBeVisible();
	await page.getByRole("button", { name: /^Save/ }).click();
	await expect
		.poll(() => saved.scaling)
		.toEqual({
			"us-west": { replicas: 2, maxReplicas: 3, cpuTarget: 70 },
			"us-east": { replicas: 2, maxReplicas: 3, cpuTarget: 70 },
		});
});
