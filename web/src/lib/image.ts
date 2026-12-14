const SHORT_DIGEST_HEX = 12;
const SHORT_REPOSITORY_LENGTH = 24;
const SHORT_TAG_LENGTH = 16;
const SHORT_SUFFIX_LENGTH = 6;
const IMPLICIT_TAG = "latest";
const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const LOCO_BUILT_PATH = new RegExp(`/ws-${UUID}/${UUID}$`);

interface ImageParts {
	path: string;
	repository: string;
	tag: string;
	digest: string;
}

export function parseImage(image: string): ImageParts {
	const at = image.indexOf("@");
	const name = at === -1 ? image : image.slice(0, at);
	const digest = at === -1 ? "" : image.slice(at + 1);
	const slash = name.lastIndexOf("/");
	const colon = name.lastIndexOf(":");
	const hasTag = colon > slash;
	const path = hasTag ? name.slice(0, colon) : name;
	const repository = path.slice(path.lastIndexOf("/") + 1);
	const tag = hasTag ? name.slice(colon + 1) : "";
	return { path, repository, tag, digest };
}

// The reference after the repository: a tag, a digest or tag@digest.
export function splitImage(image: string): { repository: string; reference: string } {
	const { path, tag, digest } = parseImage(image);
	if (tag === "") return { repository: path, reference: digest };
	return { repository: path, reference: digest === "" ? tag : `${tag}@${digest}` };
}

export function joinImage(repository: string, reference: string): string {
	if (reference === "") return repository;
	return `${repository}${reference.startsWith("sha256:") ? "@" : ":"}${reference}`;
}

export function imageName(image: string): string {
	return parseImage(image).path;
}

export function shortDigest(digest: string): string {
	const colon = digest.indexOf(":");
	return digest.slice(0, colon + 1 + SHORT_DIGEST_HEX);
}

export function imageVersion(image: string): string {
	const { tag, digest } = parseImage(image);
	if (tag !== "") return tag;
	if (digest !== "") return shortDigest(digest);
	return IMPLICIT_TAG;
}

/** An image's version for display; "—" without an image. */
export function imageTag(image: string): string {
	return image === "" ? "—" : imageVersion(image);
}

function compactImagePart(part: string, limit: number): string {
	if (part.length <= limit) return part;
	return `${part.slice(0, limit - SHORT_SUFFIX_LENGTH - 1)}…${part.slice(-SHORT_SUFFIX_LENGTH)}`;
}

export function shortImageParts(image: string): { repository: string; version: string } {
	const { repository, tag, digest } = parseImage(image);
	const shortRepository = compactImagePart(repository, SHORT_REPOSITORY_LENGTH);
	if (tag !== "") return { repository: shortRepository, version: `:${compactImagePart(tag, SHORT_TAG_LENGTH)}` };
	if (digest !== "") return { repository: shortRepository, version: `@${shortDigest(digest)}` };
	return { repository: shortRepository, version: "" };
}

/** Whether Loco built the image: its repository is the workspace and resource IDs. */
export function isLocoBuilt(image: string): boolean {
	return LOCO_BUILT_PATH.test(parseImage(image).path);
}

/** An image for display: a Loco-built image is its short digest; any other is name and tag without the registry. */
export function shortImageRef(image: string): string {
	const { digest } = parseImage(image);
	if (digest !== "" && isLocoBuilt(image)) return shortDigest(digest);
	const { repository, version } = shortImageParts(image);
	return repository + version;
}
