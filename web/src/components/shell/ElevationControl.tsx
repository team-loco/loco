import { useMutation, useQuery } from "@connectrpc/connect-query";
import {
	endSystemElevation,
	getSystemElevation,
	startSystemElevation,
} from "@gen/loco/admin/v1/admin-SystemRoleService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { ShieldAlertIcon } from "lucide-react";
import { useState } from "react";

import { Badge } from "@/components/design/Badge";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { Field } from "@/components/design/Field";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { DEFAULT_ELEVATION_SECONDS, ELEVATION_DURATIONS, elevationRemainingMs } from "@/lib/elevation";
import { toastConnectError } from "@/lib/error-handler";
import { systemAccess } from "@/lib/system";
import { formatDuration } from "@/lib/time";
import { toast } from "@/lib/toast";
import { ReasonDialog } from "@/pages/system/ReasonDialog";

const CLOCK_TICK_MS = 30_000;
const POLL_MS = 60_000;

/**
 * The break-glass control of an installation role. Without an elevation, inside System, it offers one; with an
 * elevation, anywhere, it shows the time left and ends it. Only an elevated role reaches organizations' data, and
 * each organization's audit log records the first reach of each elevation.
 */
export function ElevationControl({ inSystem }: { inSystem: boolean }) {
	const holder = systemAccess(useMyScopes().scopes) !== "none";
	const elevation = useQuery(getSystemElevation, {}, { enabled: holder, refetchInterval: POLL_MS });
	const now = useNow(CLOCK_TICK_MS).getTime();
	const remaining = elevationRemainingMs(elevation.data?.elevation, now);
	if (!holder || elevation.isPending) return null;
	if (remaining > 0) return <ElevatedBadge remaining={remaining} />;
	return inSystem ? <ElevateButton className="mr-2" /> : null;
}

/** Takes the place of an organization's data that the caller's installation role reaches only while elevated. */
export function ElevationRequired({ className }: { className?: string }) {
	return (
		<EmptyHero
			role="alert"
			className={className}
			art={
				<span className="flex size-11 items-center justify-center rounded-xl bg-warn-bg text-warn-fg">
					<ShieldAlertIcon className="size-5" aria-hidden />
				</span>
			}
			title="Elevate to open this organization"
			subtitle="Your system role reaches an organization's data only while you are elevated. Its members see your first access in their audit log, with your reason."
		>
			<ElevateButton className="mt-2" />
		</EmptyHero>
	);
}

function useRefreshElevation() {
	const queryClient = useQueryClient();
	// Every cached page may have been answered with or without the elevation, so all of them reload.
	return async () => {
		await queryClient.invalidateQueries();
	};
}

function ElevatedBadge({ remaining }: { remaining: number }) {
	const end = useMutation(endSystemElevation);
	const refresh = useRefreshElevation();
	return (
		<div role="status" className="mr-2 flex items-center gap-1.5">
			<Badge tone="warn">
				<ShieldAlertIcon className="size-3" aria-hidden />
				Elevated · {formatDuration(remaining)} left
			</Badge>
			<Button
				variant="outline"
				size="sm"
				disabled={end.isPending}
				onClick={() => {
					end.mutateAsync({}).then(
						async () => {
							toast("Elevation ended");
							await refresh();
						},
						(err: unknown) => {
							toastConnectError(err, "Failed to end the elevation");
						},
					);
				}}
			>
				End
			</Button>
		</div>
	);
}

function ElevateButton({ className }: { className: string }) {
	const [open, setOpen] = useState(false);
	const [seconds, setSeconds] = useState<string>(DEFAULT_ELEVATION_SECONDS);
	const start = useMutation(startSystemElevation);
	const refresh = useRefreshElevation();
	const close = () => {
		setOpen(false);
	};
	return (
		<>
			<Button
				variant="outline"
				size="sm"
				className={className}
				onClick={() => {
					setOpen(true);
				}}
			>
				<ShieldAlertIcon />
				Elevate
			</Button>
			<ReasonDialog
				open={open}
				title="Elevate your system role"
				description="Your system role reaches organizations' logs, traces, metrics, deployments and settings only while you are elevated. The first time you open each organization's data, its members see it in their audit log, with your reason."
				reasonHint="One line. Each organization you open records it in its audit log."
				confirmLabel="Elevate"
				pending={start.isPending}
				onSubmit={(reason) => {
					start.mutateAsync({ reason, duration: { seconds: BigInt(seconds) } }).then(
						async () => {
							close();
							toast("Elevated");
							await refresh();
						},
						(err: unknown) => {
							toastConnectError(err, "Failed to elevate");
						},
					);
				}}
				onClose={close}
			>
				<Field label="Duration">
					<SegmentedChoice label="Duration" options={ELEVATION_DURATIONS} value={seconds} onChange={setSeconds} />
				</Field>
			</ReasonDialog>
		</>
	);
}
