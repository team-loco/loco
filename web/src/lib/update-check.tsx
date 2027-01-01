import { RotateCwIcon } from "lucide-react";
import { toast } from "@/lib/toast";

// How often an open tab asks whether a newer dashboard build is being served.
const CHECK_INTERVAL_MS = 5 * 60_000;
// How long a tab waits for the served version before treating it as unknown.
const VERSION_TIMEOUT_MS = 3000;
const TOAST_ID = "loco-update";

async function servedVersion(): Promise<string | null> {
	try {
		const response = await fetch("/version.json", {
			cache: "no-store",
			signal: AbortSignal.timeout(VERSION_TIMEOUT_MS),
		});
		if (!response.ok) return null;
		const { version } = (await response.json()) as { version: string };
		return version;
	} catch {
		// Offline or mid-deploy: the next check tries again.
		return null;
	}
}

function runningVersion(): string | undefined {
	return document.querySelector<HTMLMetaElement>('meta[name="loco-version"]')?.content;
}

/** Whether the server serves a build other than the one this tab runs; false when it cannot tell. */
export async function newerBuildServed(): Promise<boolean> {
	const running = runningVersion();
	if (running === undefined) return false;
	const served = await servedVersion();
	return served !== null && served !== running;
}

export function watchForUpdates() {
	const running = runningVersion();
	// The dev server stamps no version, so there is nothing to compare against.
	if (running === undefined) return;
	let notified = running;
	const check = async () => {
		if (document.visibilityState !== "visible") return;
		const served = await servedVersion();
		if (served === null || served === notified) return;
		notified = served;
		if (served === running) {
			toast.dismiss(TOAST_ID);
			return;
		}
		toast("Loco has been updated", {
			id: TOAST_ID,
			duration: Infinity,
			icon: (
				<span className="h-[13px] w-2.5 bg-info" style={{ mask: "url(/favicon.svg) center / contain no-repeat" }} />
			),
			action: {
				label: (
					<>
						<RotateCwIcon />
						Reload
					</>
				),
				onClick: () => {
					window.location.reload();
				},
			},
			classNames: { closeButton: "opacity-100!" },
		});
	};
	setInterval(() => void check(), CHECK_INTERVAL_MS);
	document.addEventListener("visibilitychange", () => void check());
}
