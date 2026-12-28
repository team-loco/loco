import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { useState } from "react";

import { CodeBlock } from "@/components/design/CodeBlock";
import { InlineCode } from "@/components/design/InlineCode";
import { maskSecret, SecretValue } from "@/components/design/SecretValue";
import { JOIN_SECRET_NAME, VALUES_FILE, workerInstallCommand } from "@/lib/system";

import { DOCS_URL } from "../splash/links";
import { SystemTime, useFleet } from "./shared";

const INSTALL_DOCS = `${DOCS_URL}/reference/installation/#install-the-charts-with-other-tools`;

/** A join token, masked until revealed, and the commands that install the worker with it. */
export function JoinToken({
	region,
	token,
	expiresAt,
}: {
	region: string;
	token: string;
	expiresAt: Timestamp | undefined;
}) {
	const [shown, setShown] = useState(false);
	const command = workerInstallCommand(useFleet().apiVersion, token);
	return (
		<div className="flex min-w-0 flex-col gap-3">
			<div className="flex flex-col gap-1.5">
				<span className="text-[13px] font-medium">Join token</span>
				<SecretValue secret={token} shown={shown} onShownChange={setShown} noun="join token" />
				<span className="text-[12.5px] text-fg3">
					Works once and is not shown again. Expires <SystemTime ts={expiresAt} />.
				</span>
			</div>
			<div className="flex flex-col gap-1.5">
				<span className="text-[13px] font-medium">Install the worker</span>
				<span className="text-[12.5px] text-fg3">
					Run these on a cluster{" "}
					<a href={INSTALL_DOCS} target="_blank" rel="noopener noreferrer" className="text-fg underline">
						prepared for a worker
					</a>
					. <InlineCode>{VALUES_FILE}</InlineCode> is the worker&apos;s values file from{" "}
					<InlineCode>locoadm init</InlineCode>, with <InlineCode>global.region</InlineCode> set to{" "}
					<InlineCode>{region}</InlineCode>. The first command creates or replaces the Secret{" "}
					<InlineCode>{JOIN_SECRET_NAME}</InlineCode> the agent reads, so a renewed token replaces the old one.
				</span>
				<CodeBlock
					lineNumbers={false}
					wrap
					{...(shown ? {} : { label: "Install command with the join token hidden" })}
					copyLabel="Copy install command"
					copyText={command}
				>
					{shown ? command : command.replace(token, maskSecret(token, false))}
				</CodeBlock>
			</div>
		</div>
	);
}
