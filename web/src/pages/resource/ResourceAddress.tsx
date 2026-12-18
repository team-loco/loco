import { ArrowUpRightIcon } from "lucide-react";

import { CopyButton } from "@/components/design/CopyButton";

export function ResourceAddress({ url, label = url, copyName }: { url: string; label?: string; copyName: string }) {
	return (
		<div className="-mt-1.5 flex min-w-0 items-center gap-2">
			<a
				href={url}
				target="_blank"
				rel="noopener noreferrer"
				className="min-w-0 inline-flex items-center gap-1 font-mono text-[13px] text-fg2 hover:text-foreground"
			>
				<span className="truncate">{label}</span>
				<ArrowUpRightIcon aria-hidden className="size-3.5 text-fg3" />
			</a>
			<CopyButton text={url} name={copyName} />
		</div>
	);
}
