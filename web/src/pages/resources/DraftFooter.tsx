import type { Environment } from "@gen/loco/environment/v1/environment_pb";

import { Button } from "@/components/design/Button";
import { InlineCode } from "@/components/design/InlineCode";
import { SheetFooter } from "@/components/design/Sheet";
import { Spinner } from "@/components/design/Spinner";

import { FooterError } from "./DrawerSection";

/** The footer of a bucket or volume draft: where it goes, what is wrong, and discard or create. */
export function DraftFooter({
	env,
	name,
	error,
	pending,
	onDiscard,
}: {
	env: Environment;
	name: string;
	error: string | null;
	pending: boolean;
	onDiscard: () => void;
}) {
	return (
		<SheetFooter className="flex-wrap items-center">
			<span className="flex min-w-0 flex-1 flex-col gap-0.5 text-[12.5px] text-fg3 max-sm:basis-full">
				<span>
					To <InlineCode>{env.slug}</InlineCode>
				</span>
				<FooterError message={error} />
			</span>
			<Button type="button" variant="destructive-outline" disabled={pending} onClick={onDiscard}>
				Discard draft
			</Button>
			<Button type="submit" className="max-w-full" disabled={pending}>
				{pending && <Spinner aria-hidden />}
				<span className="truncate">{`Create ${name}`}</span>
			</Button>
		</SheetFooter>
	);
}
