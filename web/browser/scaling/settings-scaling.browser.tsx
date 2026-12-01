import { create } from "@bufbuild/protobuf";
import { useState } from "react";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { SizeLimitsSchema } from "@gen/loco/config/v1/config_pb";
import type { Scaling } from "@/lib/new-resource";
import { sizeOptions } from "@/lib/sizing";
import { ScalingSection } from "@/pages/resource/SettingsSections";
import type { Baseline, SettingsDraft } from "@/pages/resource/settings-draft";

import { renderApp } from "../fixture";

const start: Scaling = { replicas: 1, maxReplicas: 1, cpuTarget: 70 };
// ScalingSection reads only the baseline's per-region scaling.
const base = { scaling: { "us-west": start, "us-east": start } } as unknown as Baseline;
const sizes = sizeOptions(
	create(SizeLimitsSchema, {
		minCpuMillis: 100,
		maxCpuMillis: 4000,
		minMemoryBytes: 134217728n,
		maxMemoryBytes: 8589934592n,
		minReplicas: 1,
		maxReplicas: 10,
	}),
);

// Owns the settings draft the way the resource page does: each change merges into the draft.
function Settings({ onDraft }: { onDraft: (draft: SettingsDraft) => void }) {
	const [draft, setDraft] = useState<SettingsDraft>({});
	return (
		<ScalingSection
			draft={draft}
			base={base}
			errors={{}}
			locked={false}
			describedBy={undefined}
			sizes={sizes}
			sectionRef={undefined}
			onChange={(patch) => {
				const next = { ...draft, ...patch };
				setDraft(next);
				onDraft(next);
			}}
		/>
	);
}

test("turning on autoscaling right after increasing replicas keeps the increase in every region", async () => {
	let latest: SettingsDraft = {};
	await renderApp(
		<Settings
			onDraft={(draft) => {
				latest = draft;
			}}
		/>,
	);
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await page.getByRole("switch", { name: "Autoscaling", exact: true }).click();
	await expect.element(page.getByRole("group", { name: "Minimum replicas" })).toHaveTextContent("2");
	await expect.element(page.getByRole("group", { name: "Maximum replicas" })).toHaveTextContent("3");
	expect(latest.scaling).toEqual({
		"us-west": { replicas: 2, maxReplicas: 3, cpuTarget: 70 },
		"us-east": { replicas: 2, maxReplicas: 3, cpuTarget: 70 },
	});
});
