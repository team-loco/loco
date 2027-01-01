import { useState, type ReactNode } from "react";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { SheetBody, SheetFooter } from "@/components/design/Sheet";
import { Spinner } from "@/components/design/Spinner";
import { useStorageCreate } from "@/hooks/useStorageCreate";

import { FooterError } from "./DrawerSection";

type CreateInput = Parameters<ReturnType<typeof useStorageCreate>["create"]>[0];

/** What the forms of stored data share. */
export interface StorageFormProps {
	workspaceId: string;
	env: Environment;
	regions: RegionInfo[];
	defaultRegion: string;
	holder: string | null;
	onCreated: (resourceId: string) => void;
	onDiscard: () => void;
}

/** The form of a bucket, volume or database draft: its sections and footer. The draft panel supplies the header. */
export function DraftForm({
	workspaceId,
	env,
	name,
	holder,
	problem,
	input,
	onCreated,
	onDiscard,
	children,
}: {
	workspaceId: string;
	env: Environment;
	name: string;
	holder: string | null;
	/** Why the draft can't be created yet. */
	problem: string | null;
	input: () => CreateInput;
	onCreated: (resourceId: string) => void;
	onDiscard: () => void;
	/** The sections; each edit calls `clearError`, and `tried` is true once Create was pressed. */
	children: (state: { tried: boolean; clearError: () => void }) => ReactNode;
}) {
	const { isPending, error, create, clearError } = useStorageCreate(workspaceId, env);
	const [tried, setTried] = useState(false);
	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				setTried(true);
				if (problem !== null || isPending) return;
				void create(input()).then((id) => {
					if (id !== undefined) onCreated(id);
				});
			}}
		>
			<SheetBody className="gap-0 py-0 [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0">
				{holder !== null && (
					<div>
						<Notice>
							{`${holder} already uses this name or slug in this workspace. Creating this draft will fail; discard it and start again with another name.`}
						</Notice>
					</div>
				)}
				{children({ tried, clearError })}
			</SheetBody>
			<SheetFooter className="flex-wrap items-center">
				<span className="flex min-w-0 flex-1 flex-col gap-0.5 text-[12.5px] text-fg3 max-sm:basis-full">
					<span>
						To <InlineCode>{env.slug}</InlineCode>
					</span>
					<FooterError message={(tried ? problem : null) ?? error} />
				</span>
				<Button type="button" variant="destructive-outline" disabled={isPending} onClick={onDiscard}>
					Discard draft
				</Button>
				<Button type="submit" className="max-w-full" disabled={isPending}>
					{isPending && <Spinner aria-hidden />}
					<span className="truncate">{`Create ${name}`}</span>
				</Button>
			</SheetFooter>
		</form>
	);
}
