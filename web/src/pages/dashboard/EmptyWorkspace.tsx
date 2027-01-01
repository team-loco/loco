import { Scope } from "@gen/loco/token/v1/token_pb";
import {
	ArchiveIcon,
	ArrowUpRightIcon,
	BoxIcon,
	CheckIcon,
	ChevronRightIcon,
	CirclePlayIcon,
	CopyIcon,
	DatabaseIcon,
	GitBranchIcon,
	HardDriveIcon,
	ZapIcon,
} from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";

import { BASE_URL } from "@/auth/connect-transport";
import { Button } from "@/components/design/Button";
import { CopyButton } from "@/components/design/CopyButton";
import { EmptyHero } from "@/components/design/EmptyHero";
import { InlineCode } from "@/components/design/InlineCode";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useCopy } from "@/hooks/useCopy";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useRepositoryBlockedReason } from "@/hooks/useGitHubConnect";
import { useMyScopes } from "@/hooks/useMyScopes";
import { signInCommand } from "@/lib/cli-commands";
import { blockedNotice } from "@/lib/new-resource";
import {
	NEW_CACHE,
	NEW_DATABASE,
	NEW_REPOSITORY,
	NEW_SOURCE_PARAM,
	newBucketPath,
	newDatabasePath,
	newJobPath,
	newResourcePath,
	newVolumePath,
} from "@/lib/routes";
import { AGENT_PROMPT, DOCS_GET_STARTED, INSTALL_COMMAND } from "@/pages/splash/links";

/** Shown by the dashboard and the resources page while the workspace has no resources. */
export function EmptyWorkspace() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active } = useEnvironments();
	const orgId = activeOrgId ?? "";
	const workspaceId = activeWorkspaceId ?? "";
	const canWrite = useMyScopes().holds(orgId, workspaceId, Scope.WRITE);
	const repositoryBlocked = useRepositoryBlockedReason(orgId);
	const blocked = blockedNotice(canWrite, active !== undefined);

	if (blocked !== null) {
		return (
			<EmptyHero title={blocked.title} subtitle={blocked.body}>
				<DocsLink />
			</EmptyHero>
		);
	}

	// A missing environment is one of the blocked notices above.
	const env = { env: active!.slug };
	const serviceHref = newResourcePath(orgId, workspaceId, env);
	const repositoryHref = newResourcePath(orgId, workspaceId, { ...env, [NEW_SOURCE_PARAM]: NEW_REPOSITORY });

	return (
		<section className="rounded-overlay bg-panel p-[clamp(20px,3.4vw,40px)]">
			<h2 className="m-0 mb-7 text-2xl font-normal tracking-[-0.03em]">Create your first resource</h2>
			<div className="flex flex-wrap items-start gap-x-12 gap-y-8">
				<div className="min-w-0 flex-[1_1_320px]">
					<h3 className="m-0 mb-3 text-md font-medium">Choose a type</h3>
					<ul className="m-0 list-none divide-y divide-line overflow-hidden rounded-lg border border-line bg-background p-0">
						<TypeRow
							icon={<GitBranchIcon />}
							title="Service from a repository"
							description={repositoryBlocked ?? "Build and run code from GitHub"}
							href={repositoryBlocked === null ? repositoryHref : null}
						/>
						<TypeRow
							icon={<BoxIcon />}
							title="Service from a container image"
							description="Run a public image"
							href={serviceHref}
						/>
						<TypeRow
							icon={<CirclePlayIcon />}
							title="Job"
							description="Run a task on a schedule or on request"
							href={newJobPath(orgId, workspaceId, env)}
						/>
						<TypeRow
							icon={<DatabaseIcon />}
							title="Database"
							description="PostgreSQL, Redis or MongoDB with its own disk"
							href={newDatabasePath(orgId, workspaceId, NEW_DATABASE, env)}
						/>
						<TypeRow
							icon={<ZapIcon />}
							title="Cache"
							description="Redis with its own disk"
							href={newDatabasePath(orgId, workspaceId, NEW_CACHE, env)}
						/>
						<TypeRow
							icon={<ArchiveIcon />}
							title="Bucket"
							description="Store files with an S3-compatible API"
							href={newBucketPath(orgId, workspaceId, env)}
						/>
						<TypeRow
							icon={<HardDriveIcon />}
							title="Volume"
							description="A disk that keeps its files, for a database such as Postgres"
							href={newVolumePath(orgId, workspaceId, env)}
						/>
					</ul>
				</div>
				<div className="min-w-0 flex-[1_1_320px]">
					<h3 className="m-0 mb-3 text-md font-medium">Use the CLI</h3>
					<ol className="m-0 flex list-none flex-col gap-4 p-0">
						<Step number={1} title="Install the CLI" command={INSTALL_COMMAND} />
						<Step number={2} title="Sign in" command={signInCommand(BASE_URL, window.location.origin)} />
						<Step number={3} title="Choose this workspace" command={`loco use ${orgId}/${workspaceId}`} />
						<Step number={4} title="Deploy from your app's folder" command="loco deploy --port 8080">
							<span className="text-[12.5px] text-fg3">
								Use the port your app listens on. Leave out <InlineCode>--port</InlineCode> for a worker.
							</span>
						</Step>
					</ol>
				</div>
			</div>
			<div className="mt-8 flex flex-wrap items-center gap-3 border-t border-line2 pt-5">
				<span className="flex-[1_1_240px] text-[13.5px] text-fg2">
					Using a coding agent? Give it a prompt that deploys your app.
				</span>
				<CopyPromptButton />
				<DocsLink />
			</div>
		</section>
	);
}

/** One resource type; a null href disables it, and the description says why. */
function TypeRow({
	icon,
	title,
	description,
	href,
}: {
	icon: ReactNode;
	title: string;
	description: string;
	href: string | null;
}) {
	const row = "flex min-h-16 items-center gap-3.5 px-4 py-2.5 [&_svg]:size-4.5 [&_svg]:shrink-0";
	const content = (
		<>
			<span className="flex text-fg2">{icon}</span>
			<span className="flex min-w-0 flex-1 flex-col gap-0.5">
				<span className="text-md font-medium">{title}</span>
				<span className="text-[13px] text-fg3">{description}</span>
			</span>
		</>
	);
	return (
		<li>
			{href === null ? (
				<div role="link" aria-disabled="true" className={`${row} opacity-60`}>
					{content}
				</div>
			) : (
				<Link
					to={href}
					className={`${row} text-foreground no-underline hover:bg-panel2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring`}
				>
					{content}
					<ChevronRightIcon className="text-fg3" />
				</Link>
			)}
		</li>
	);
}

function Step({
	number,
	title,
	command,
	children,
}: {
	number: number;
	title: string;
	command: string;
	children?: ReactNode;
}) {
	return (
		<li className="flex flex-col gap-1.5">
			<span className="text-[13.5px]">
				<span className="inline-block w-4.5 text-fg3">{number}</span>
				{title}
			</span>
			<div className="flex items-center gap-2 rounded-control border border-line bg-background py-1.5 pr-1.5 pl-3">
				<code className="min-w-0 flex-1 font-mono text-[12.5px] [overflow-wrap:anywhere]">{command}</code>
				<CopyButton text={command} name={`Copy command: ${title}`} />
			</div>
			{children}
		</li>
	);
}

function CopyPromptButton() {
	const [copied, copy] = useCopy();
	return (
		<Button
			variant="outline"
			size="lg"
			onClick={() => {
				copy("prompt", AGENT_PROMPT);
			}}
		>
			{copied === null ? <CopyIcon /> : <CheckIcon />}
			{copied === null ? "Copy prompt" : "Copied"}
		</Button>
	);
}

function DocsLink() {
	return (
		<Button
			variant="ghost"
			size="lg"
			nativeButton={false}
			render={<a href={DOCS_GET_STARTED} target="_blank" rel="noopener noreferrer" />}
		>
			Read the docs
			<ArrowUpRightIcon />
		</Button>
	);
}
