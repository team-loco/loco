import { withCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";

/** Names the settings sections whose edits gave way to a change someone else saved. */
export function ChangedNotice({ name, sections }: { name: string; sections: readonly string[] }) {
	return (
		<Notice tone="warn" role="status" title={withCode`${name} changed since you opened it`}>
			Nothing was saved. These sections show their current values: {sections.join(", ")}. Make your changes to them
			again, then save.
		</Notice>
	);
}
