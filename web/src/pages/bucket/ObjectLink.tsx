import { useMutation, useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { getBucketObjectURL } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { LinkIcon } from "lucide-react";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { InlineCode } from "@/components/design/InlineCode";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { useCopy } from "@/hooks/useCopy";
import { toastConnectError } from "@/lib/error-handler";

import { baseName, linkLifetimes } from "./object-path";

const HOUR_SECONDS = 3600n;

/** Copies a signed link to one object that works for the picked lifetime. */
export function ObjectLink({
	resourceId,
	environmentId,
	objectKey,
}: {
	resourceId: string;
	environmentId: string;
	objectKey: string;
}) {
	const link = useMutation(getBucketObjectURL, {
		onError: (error) => {
			toastConnectError(error, "Couldn't create a link to this object");
		},
	});
	const [copied, copy] = useCopy();
	const config = useQuery(getConfig, {});
	const defaultLifetime = config.data?.bucketLinkLifetime?.seconds ?? (config.isError ? HOUR_SECONDS : undefined);
	const [picked, setPicked] = useState<string>();
	const lifetimes = linkLifetimes(defaultLifetime === undefined ? undefined : Number(defaultLifetime));
	const lifetime = lifetimes.find((option) => option.value === (picked ?? defaultLifetime?.toString()));

	const copyLink = () => {
		if (lifetime === undefined) return;
		const makeLink = async () => {
			const { url } = await link.mutateAsync({
				resourceId,
				environmentId,
				key: objectKey,
				lifetime: { seconds: BigInt(lifetime.value) },
			});
			return url;
		};
		copy(
			"link",
			makeLink(),
			<>
				Copied a link to <InlineCode>{baseName(objectKey)}</InlineCode> that works for {lifetime.label}
			</>,
		);
	};
	return (
		<section className="flex flex-col gap-2">
			<h3 className="m-0 text-[13px] font-normal text-fg3">Link</h3>
			<div className="flex flex-wrap items-center gap-2">
				<span className="text-[13px]">Works for</span>
				<SegmentedChoice
					label="Link lifetime"
					className="flex w-max max-w-full flex-wrap"
					options={lifetimes}
					value={lifetime?.value ?? ""}
					onChange={setPicked}
				/>
				<Button variant="outline" size="sm" disabled={link.isPending || lifetime === undefined} onClick={copyLink}>
					<LinkIcon />
					{copied === null ? "Copy link" : "Copied"}
				</Button>
			</div>
			<span className="text-[12.5px] text-fg3">
				Anyone with the link can read this object until the link expires. It stops sooner if the object is deleted, or
				within 24 hours of the bucket&apos;s keys being rotated.
			</span>
		</section>
	);
}
