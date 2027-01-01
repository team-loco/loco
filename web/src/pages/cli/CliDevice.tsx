import { InlineCode } from "@/components/design/InlineCode";
import { Spinner } from "@/components/design/Spinner";
import { Code } from "@connectrpc/connect";
import { useMutation, useQuery } from "@connectrpc/connect-query";
import { useState, type SubmitEvent } from "react";
import { useQueryState } from "nuqs";

import { approveDeviceLogin, getDeviceLogin } from "@gen/loco/auth/v1/auth-AuthService_connectquery";
import type { GetDeviceLoginResponse } from "@gen/loco/auth/v1/auth_pb";

import { useAuth } from "@/auth/AuthProvider";
import { Button } from "@/components/design/Button";
import { FailedReads } from "@/components/design/FailedReads";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { useHeldRead } from "@/hooks/useHeldError";
import { getErrorMessage } from "@/lib/error-handler";
import { formatHourMinute, formatMonthDayYear, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { describeDevice } from "@/pages/settings/sessions";

import { CliCard } from "./CliCard";
import { TerminalCode } from "./TerminalCode";

const USER_CODE_LENGTH = 8;

function DeviceDetails({ device }: { device: GetDeviceLoginResponse }) {
	const pref = useTimePreferences();
	const { label, system, version } = describeDevice(device.userAgent, device.ipAddress);
	const requested = maybeTsMs(device.requestedAt);
	const rows = [
		["Device", label],
		["System", system],
		["Version", version],
		["IP address", device.ipAddress],
		[
			"Requested",
			requested === undefined ? "" : `${formatMonthDayYear(requested, pref)}, ${formatHourMinute(requested, pref)}`,
		],
	].filter(([, value]) => value !== "");
	return (
		<dl
			aria-label="Requesting device"
			className="m-0 flex flex-col gap-1.5 rounded-[10px] bg-panel px-4 py-3 text-[12.5px]"
		>
			{rows.map(([term, value]) => (
				<div key={term} className="flex justify-between gap-3">
					<dt className="text-fg3">{term}</dt>
					<dd className="m-0 min-w-0 text-right font-mono break-words">{value}</dd>
				</div>
			))}
		</dl>
	);
}

export function CliDevice() {
	const [linkedCode] = useQueryState("code");
	const [userCode, setUserCode] = useState(linkedCode ?? "");
	const { user } = useAuth();
	const complete = userCode.replace(/[^a-z0-9]/gi, "").length === USER_CODE_LENGTH;
	const device = useQuery(getDeviceLogin, { userCode }, { enabled: user !== null && complete, retry: false });
	const loadError = useHeldRead(device);
	const approve = useMutation(approveDeviceLogin);

	const submit = (event: SubmitEvent<HTMLFormElement>) => {
		event.preventDefault();
		approve.mutate({ userCode });
	};

	const codeError = approve.error ?? (loadError?.code === Code.NotFound ? loadError : null);
	const unknownCode = codeError?.code === Code.NotFound;
	const errorText = codeError !== null ? getErrorMessage(codeError, "Could not sign in the device") : undefined;

	if (approve.isSuccess) {
		return (
			<CliCard title="Device signed in">
				{() => <p className="m-0 text-center text-[13.5px] text-fg2">You can return to your terminal.</p>}
			</CliCard>
		);
	}

	return (
		<CliCard title="Sign in a device" terminalCode={linkedCode}>
			{(email) => (
				<form className="flex flex-col gap-4" onSubmit={submit}>
					<p className="m-0 text-center text-[13.5px] text-fg2">
						{linkedCode === null ? "Enter the code shown by " : "Approve the device running "}
						<InlineCode>loco login --device</InlineCode> to sign it in as{" "}
						<span className="font-medium text-foreground">{email}</span>.
					</p>
					{linkedCode === null ? (
						<Field label="Device code" error={errorText}>
							<Input
								value={userCode}
								required
								autoComplete="off"
								autoCapitalize="characters"
								spellCheck={false}
								placeholder="XXXX-XXXX"
								className="font-mono tracking-widest uppercase"
								onChange={(event) => {
									setUserCode(event.target.value);
									if (approve.isError) approve.reset();
								}}
							/>
						</Field>
					) : (
						<TerminalCode code={linkedCode}>
							{errorText !== undefined && (
								<span role="alert" className="text-[12.5px] text-bad-fg">
									{errorText}
								</span>
							)}
						</TerminalCode>
					)}
					{device.data !== undefined && <DeviceDetails device={device.data} />}
					{device.data === undefined && !unknownCode && (
						<FailedReads failures={[{ what: "the device’s details", error: loadError, retry: device.refetch }]} />
					)}
					<Button
						type="submit"
						size="xl"
						className="w-full"
						disabled={approve.isPending || unknownCode || userCode.trim() === ""}
					>
						{approve.isPending && <Spinner className="size-4" />}
						Approve
					</Button>
				</form>
			)}
		</CliCard>
	);
}
