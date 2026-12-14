import { CopyIcon } from "lucide-react";

import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { withCode } from "@/components/design/InlineCode";
import { useCopy } from "@/hooks/useCopy";

/** The menu items that copy a bucket's virtual-hosted address and its region's S3 endpoint; one that is not known is disabled. */
export function BucketCopyItems({ address, endpoint }: { address: string | null; endpoint: string | null }) {
	const [, copy] = useCopy();
	const items = [
		{ key: "address", label: "Copy bucket address", text: address },
		{ key: "endpoint", label: "Copy S3 endpoint", text: endpoint },
	];
	return items.map(({ key, label, text }) => (
		<DropdownMenuItem
			key={key}
			disabled={text === null}
			onClick={() => {
				if (text !== null) copy(key, text, withCode`Copied ${text}`);
			}}
		>
			<CopyIcon className="text-fg3" />
			{label}
		</DropdownMenuItem>
	));
}
