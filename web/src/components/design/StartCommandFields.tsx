import type { ComponentProps } from "react";

import type { RailpackQuery } from "@/hooks/useRailpackStart";

import { CommandFields } from "./CommandFields";
import { PartialError } from "./ErrorState";
import { Skeleton } from "./Skeleton";

/** The start command of an image whose build is read first, to tell whether Railpack made it. */
export function StartCommandFields({
	railpack,
	...fields
}: Omit<ComponentProps<typeof CommandFields>, "railpack"> & { railpack: RailpackQuery }) {
	if (railpack.loading) return <Skeleton className="h-16 w-full" />;
	if (railpack.error !== null) {
		return (
			<PartialError
				title="Couldn’t load the start command"
				detail="The build of this image is unavailable."
				error={railpack.error}
				onRetry={railpack.refetch}
			/>
		);
	}
	return <CommandFields {...fields} railpack={railpack.start} />;
}
