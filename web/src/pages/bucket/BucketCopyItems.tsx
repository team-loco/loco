import { CopyIcon } from "lucide-react";
import type { BucketAddress } from "@gen/loco/domain/v1/domain_pb";

import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { withCode } from "@/components/design/InlineCode";
import { useCopy } from "@/hooks/useCopy";

/** The menu items that copy a bucket's address and its S3 endpoint, disabled while it has none. */
export function BucketCopyItems({ address }: { address: BucketAddress | undefined }) {
	const [, copy] = useCopy();
	const items = [
		{ key: "address", label: "Copy bucket address", text: address?.url },
		{ key: "endpoint", label: "Copy S3 endpoint", text: address?.endpoint },
	];
	return items.map(({ key, label, text }) => (
		<DropdownMenuItem
			key={key}
			disabled={text === undefined}
			onClick={() => {
				if (text !== undefined) copy(key, text, withCode`Copied ${text}`);
			}}
		>
			<CopyIcon className="text-fg3" />
			{label}
		</DropdownMenuItem>
	));
}
