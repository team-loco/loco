import { ClockFormat, TimeDisplay } from "@gen/loco/user/v1/preferences_pb";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterFreshnessSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { LastTelemetry } from "@/pages/system/ClusterTable";
import { SystemTime } from "@/pages/system/shared";
import { renderConsole } from "../fixture";
import { systemApi } from "./system-fixture";

test("system dates respect the viewer's local 12-hour preference", async () => {
	const api = systemApi();
	api.preferences.account.timeDisplay = TimeDisplay.LOCAL;
	api.preferences.account.clockFormat = ClockFormat.CLOCK_FORMAT_12_HOUR;
	const date = new Date(2026, 11, 3, 23, 51);
	await renderConsole(
		<>
			<SystemTime ts={timestampFromMs(date.getTime())} />
			<LastTelemetry
				freshness={create(ClusterFreshnessSchema, { lastReceivedAt: timestampFromMs(date.getTime()) })}
				error={null}
			/>
		</>,
		{ api, route: "/system" },
	);
	await expect.element(page.getByRole("main")).toMatchTextContent("11:51:00 PM");
	const times = page.getByRole("main").element().querySelectorAll("time");
	expect(times[1]?.title).toContain("11:51:00 PM");
});
