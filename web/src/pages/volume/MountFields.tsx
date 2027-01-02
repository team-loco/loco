import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { USER_HINT } from "@/lib/volume";

/** What the folder is, and where the database images keep their data. */
function FolderHint({ noun }: { noun: string }) {
	return (
		<>
			<span className="block">Where the {noun} sees the volume's files.</span>
			<span className="block">
				Postgres 18 and newer: <InlineCode>/var/lib/postgresql</InlineCode>
			</span>
			<span className="block">
				Postgres 17 and older: <InlineCode>/var/lib/postgresql/data</InlineCode>, with the variable{" "}
				<InlineCode>PGDATA</InlineCode> set to <InlineCode>/var/lib/postgresql/data/pgdata</InlineCode>
			</span>
			<span className="block">
				MongoDB: <InlineCode>/data/db</InlineCode>
			</span>
		</>
	);
}

/** The folder and user a service or job sees its volume as. */
export function MountFields({
	noun,
	path,
	user,
	pathError,
	userError,
	disabled,
	onChange,
}: {
	noun: "service" | "job";
	path: string;
	user: string;
	pathError: string | null;
	userError: string | null;
	disabled?: boolean;
	onChange: (next: { path?: string; user?: string }) => void;
}) {
	return (
		<>
			<Field label="Folder" hint={<FolderHint noun={noun} />} error={pathError}>
				<Input
					value={path}
					className="font-mono"
					placeholder="/data"
					autoComplete="off"
					spellCheck={false}
					disabled={disabled}
					onChange={(e) => {
						onChange({ path: e.target.value });
					}}
				/>
			</Field>
			<Field label="Runs as user" hint={USER_HINT} error={userError}>
				<Input
					value={user}
					className="font-mono"
					inputMode="numeric"
					placeholder="The image's own"
					autoComplete="off"
					disabled={disabled}
					onChange={(e) => {
						onChange({ user: e.target.value });
					}}
				/>
			</Field>
		</>
	);
}
