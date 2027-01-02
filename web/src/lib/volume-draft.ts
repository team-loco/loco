import type { ReactNode } from "react";
import type { VolumeMount } from "@gen/loco/deployment/v1/volume_pb";

import { derivedSlugError, nameError } from "@/lib/slug";

/** A pending attach of a volume to a service or job, or the detach of the attached one (`null`). */
export type VolumeEdit = null | {
	/** Unset until the user picks; the editor then offers an existing volume where one is free. */
	source?: "existing" | "new" | undefined;
	/** The existing volume to attach. */
	volumeId?: string | undefined;
	/** The name, region and size of a volume the save creates. */
	name?: string | undefined;
	region?: string | undefined;
	size?: string | undefined;
	path: string;
	user: string;
};

/** The edit of the attached volume's own folder and user. */
export function mountedEdit(mount: VolumeMount): NonNullable<VolumeEdit> {
	return { source: "existing", volumeId: mount.volumeId, path: mount.path, user: mount.user?.toString() ?? "" };
}

/** The edit, or undefined where it leaves the saved mount as it is. */
export function mountChange(edit: VolumeEdit | undefined, mount: VolumeMount | undefined): VolumeEdit | undefined {
	if (edit === undefined) return undefined;
	if (edit === null) return mount === undefined ? undefined : null;
	if (mount === undefined) return edit;
	const saved = mountedEdit(mount);
	const sameVolume = edit.source === "existing" && edit.volumeId === saved.volumeId;
	const sameSettings = edit.path === saved.path && edit.user === saved.user;
	return sameVolume && sameSettings ? undefined : edit;
}

interface Taken {
	names: ReadonlySet<string>;
	slugs: ReadonlySet<string>;
}

/** The name a new volume takes when none is typed. */
export function defaultVolumeName(ownerSlug: string): string {
	return `${ownerSlug}-volume`;
}

export function volumeNameError(name: string, taken: Taken): ReactNode {
	return nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs);
}

/** The default name where it is free, else none. */
export function filledVolumeName(defaultName: string, taken: Taken): string {
	return volumeNameError(defaultName, taken) === null ? defaultName : "";
}
