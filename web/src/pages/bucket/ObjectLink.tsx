import { useMutation, useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { getBucketObjectURL } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { LinkIcon } from "lucide-react";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { useCopy } from "@/hooks/useCopy";
import { toastConnectError } from "@/lib/error-handler";

import { linkLifetimes } from "./object-path";

/** Copies a signed link to one object that works for the picked lifetime. Mounted per object, so a pick stays with its object. */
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
	const defaultLifetime = useQuery(getConfig, {}).data?.bucketLinkLifetime?.seconds;
	const [picked, setPicked] = useState<string>();
	const lifetimes = linkLifetimes(defaultLifetime === undefined ? undefined : Number(defaultLifetime));
	const lifetime = lifetimes.find((option) => option.value === (picked ?? defaultLifetime?.toString()));

	const copyLink = (seconds: string, label: string) => {
		const makeLink = async () => {
			const { url } = await link.mutateAsync({
				resourceId,
				environmentId,
				key: objectKey,
				lifetime: { seconds: BigInt(seconds) },
			});
			return url;
		};
		copy("link", makeLink(), `Copied a link that works for ${label}`);
	};
	return (
		<section className="flex flex-col gap-2">
			<h3 className="m-0 text-[13px] font-normal text-fg3">Link</h3>
			<div className="flex flex-wrap items-center gap-2">
				<span className="text-[13px]">Works for</span>
				<SegmentedChoice
					label="Link lifetime"
					className="flex w-max"
					options={lifetimes}
					value={lifetime?.value ?? ""}
					onChange={setPicked}
				/>
				<Button
					variant="outline"
					size="sm"
					disabled={link.isPending || lifetime === undefined}
					onClick={() => {
						if (lifetime !== undefined) copyLink(lifetime.value, lifetime.label);
					}}
				>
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
