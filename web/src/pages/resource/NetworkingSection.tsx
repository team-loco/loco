import { useMutation } from "@connectrpc/connect-query";
import { EllipsisIcon } from "lucide-react";
import { useState } from "react";
import { toast } from "@/lib/toast";
import {
	checkDomainAvailability,
	deleteResourceDomain,
	updateResourceDomain,
} from "@gen/loco/domain/v1/domain-DomainService_connectquery";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";
import type { AppDomain, ResourceDomain } from "@gen/loco/domain/v1/domain_pb";

import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { AppDomainInput } from "@/components/design/AppDomainInput";
import { Switch } from "@/components/design/Switch";
import { useDomainAvailability } from "@/hooks/useDomainAvailability";
import { toastConnectError } from "@/lib/error-handler";
import { domainCoverage } from "@/lib/app-domain";

import { MANAGED_NOTICE_ID } from "./ManagedNotice";
import { SettingsBlock, type SectionProps } from "./SettingsSections";
import { InlineCode, withCode } from "@/components/design/InlineCode";

const HOST = /^(?=.{1,253}$)([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;

function DomainRow({
	domain,
	served,
	running,
	managed,
	onChanged,
}: {
	domain: ResourceDomain;
	served: readonly string[];
	running: readonly string[];
	managed: boolean;
	onChanged: () => void;
}) {
	const [editing, setEditing] = useState<string | null>(null);
	const remove = useMutation(deleteResourceDomain);
	const check = useMutation(checkDomainAvailability);
	const update = useMutation(updateResourceDomain);
	const busy = update.isPending || check.isPending;
	const { serving, missing } = domainCoverage(served, running);

	const saveEdit = async () => {
		// A running settings save locks the row, an open hostname edit included.
		if (editing === null || managed) return;
		const host = editing.trim().toLowerCase();
		if (host === domain.domain) {
			setEditing(null);
			return;
		}
		if (!HOST.test(host)) {
			toast.error(
				<>
					Enter a valid hostname, like <InlineCode>app.example.com</InlineCode>.
				</>,
			);
			return;
		}
		try {
			const res = await check.mutateAsync({ domain: host });
			if (!res.isAvailable) {
				toast.error(withCode`${host} is already in use.`);
				return;
			}
			await update.mutateAsync({ domainId: domain.id, domain: host });
			setEditing(null);
			onChanged();
		} catch (err) {
			toastConnectError(err, "Failed to update domain");
		}
	};

	if (editing !== null) {
		return (
			<div className="flex items-center gap-2 border-b border-line px-4 py-1.5">
				<Input
					autoFocus
					aria-label={`Hostname for ${domain.domain}`}
					value={editing}
					disabled={managed}
					onChange={(e) => {
						setEditing(e.target.value);
					}}
					onKeyDown={(e) => {
						if (e.key === "Enter") void saveEdit();
						if (e.key === "Escape") setEditing(null);
					}}
					className="flex-1"
				/>
				<Button
					variant="outline"
					onClick={() => {
						setEditing(null);
					}}
				>
					Cancel
				</Button>
				<Button disabled={managed || busy} onClick={() => void saveEdit()}>
					Save
				</Button>
			</div>
		);
	}

	return (
		<div className="flex min-h-11 flex-wrap items-center gap-x-3 gap-y-1 border-b border-line px-4 py-2">
			<a
				href={`https://${domain.domain}`}
				target="_blank"
				rel="noopener noreferrer"
				className="w-full font-mono text-[12.5px] font-medium [overflow-wrap:anywhere] sm:w-auto sm:min-w-0 sm:flex-1"
			>
				{domain.domain}
			</a>
			<span className="font-mono text-[11.5px] whitespace-nowrap text-fg3">
				{serving.length === 0 ? "no regions" : serving.join(", ")}
			</span>
			{missing.length > 0 && (
				<span className="text-[11.5px] whitespace-nowrap text-warn-fg">not served in {missing.join(", ")}</span>
			)}
			<div className="flex items-center justify-end gap-1.5">
				<DropdownMenu>
					<DropdownMenuTrigger
						disabled={managed}
						render={
							<Button
								variant="ghost"
								size="icon-sm"
								className="text-fg3"
								aria-label={`Actions for ${domain.domain}`}
								aria-describedby={managed ? MANAGED_NOTICE_ID : undefined}
							/>
						}
					>
						<EllipsisIcon />
					</DropdownMenuTrigger>
					<DropdownMenuContent align="end" className="w-auto min-w-[180px]">
						<DropdownMenuItem
							onClick={() => {
								setEditing(domain.domain);
							}}
						>
							Edit hostname
						</DropdownMenuItem>
						<DropdownMenuItem
							variant="destructive"
							disabled={remove.isPending}
							onClick={() => {
								remove.mutate(
									{ domainId: domain.id },
									{
										onSuccess: () => {
											toast.success(
												withCode`Removed ${domain.domain}. The service becomes private on its next deployment.`,
											);
											onChanged();
										},
										onError: (err) => {
											toastConnectError(err, "Failed to remove domain");
										},
									},
								);
							}}
						>
							Remove
						</DropdownMenuItem>
					</DropdownMenuContent>
				</DropdownMenu>
			</div>
		</div>
	);
}

export function NetworkingSection({
	draft,
	base,
	errors,
	locked,
	describedBy,
	onChange,
	domains,
	appDomains,
	regions,
	served,
	worker,
	onDomainsChanged,
}: SectionProps & {
	worker: boolean;
	domains: ResourceDomain[];
	appDomains: AppDomain[];
	regions: readonly RegionInfo[];
	served: string[];
	onDomainsChanged: () => void;
}) {
	const own = domains.map((d) => d.domain);
	const running = Object.keys(base.regions).filter((r) => base.regions[r] === true);
	const isPublic = draft.isPublic ?? base.isPublic;
	const adding = isPublic && !base.isPublic;
	const appDomain = draft.appDomain ?? served[0] ?? "";
	const subdomain = draft.subdomain ?? "";
	const check = useDomainAvailability(adding ? subdomain : "", appDomain, own);
	const draftError = check.state === "empty" ? (errors.subdomain ?? errors.appDomain) : undefined;

	if (worker) {
		return (
			<SettingsBlock id="set-net" title="Networking">
				<span className="text-[12.5px] text-fg3">
					This resource has no port, so it runs as a worker: it takes no traffic and has no domain or health check.
				</span>
			</SettingsBlock>
		);
	}

	return (
		<SettingsBlock id="set-net" title="Networking">
			<div className="flex items-center justify-between gap-4">
				<span className="flex flex-col gap-0.5">
					<span className="text-[13.5px] font-medium">Public</span>
					<span className="text-[12.5px] text-fg3">
						{base.isPublic && !isPublic
							? "Saving removes the domain and redeploys, so the resource only answers inside the workspace."
							: "Expose this resource on the internet over HTTPS."}
					</span>
				</span>
				<Switch
					checked={isPublic}
					disabled={locked}
					aria-label="Public"
					aria-describedby={describedBy}
					onCheckedChange={(checked: boolean) => {
						onChange({ isPublic: checked, appDomain, subdomain: draft.subdomain ?? base.slug });
					}}
				/>
			</div>
			<Field label="Port" error={errors.port} hint="The port the container listens on.">
				<Input
					className="max-w-[200px] font-mono"
					inputMode="numeric"
					value={draft.port ?? base.port}
					disabled={locked}
					aria-describedby={describedBy}
					aria-invalid={errors.port !== undefined}
					onChange={(e) => {
						onChange({ port: e.target.value });
					}}
				/>
			</Field>
			{adding && (
				<div className="flex min-w-0 flex-col gap-1.5">
					<span className="text-[13px] font-medium">Domain</span>
					<AppDomainInput
						className="max-w-[460px]"
						disabled={locked}
						subdomain={subdomain}
						appDomain={appDomain}
						options={appDomains.filter((d) => served.includes(d.domain))}
						regions={regions}
						check={check}
						owner={base.name}
						onSubdomainChange={(next) => {
							onChange({ subdomain: next });
						}}
						onAppDomainChange={(next) => {
							onChange({ appDomain: next });
						}}
					/>
					{draftError !== undefined && <span className="text-[12.5px] text-bad-fg">{draftError}</span>}
				</div>
			)}
			{isPublic && base.isPublic && (
				<div className="flex flex-col gap-1.5">
					<span className="text-[13px] font-medium">Domain</span>
					<div className="overflow-hidden rounded-card border border-line bg-background">
						{domains.map((d) => (
							<DomainRow
								key={d.id}
								domain={d}
								served={appDomains.find((p) => p.domain === d.appDomain)?.regions ?? []}
								running={running}
								managed={locked}
								onChanged={onDomainsChanged}
							/>
						))}
					</div>
					<span className="text-[12.5px] text-fg3">
						Domain changes apply right away and take effect on the next deployment.
					</span>
				</div>
			)}
		</SettingsBlock>
	);
}
