import { StorageKind, type StorageProblem } from "@gen/loco/admin/v1/storage_pb";
import { Link } from "react-router";

import { DocsButton } from "@/components/design/DocsButton";
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { clusterPath, orgPath } from "@/lib/system";

import { Fact, SystemTime } from "./shared";
import { problemDocs, problemStyle } from "./storage-model";

const LINK = "underline decoration-line2 underline-offset-4 hover:decoration-current";

/** The details of one problem; `problem` undefined keeps the drawer closed. */
export function StorageProblemSheet({
	problem,
	listed,
	onClose,
}: {
	problem: StorageProblem | undefined;
	/** Whether the problem is on the shown page of the list. */
	listed: boolean;
	onClose: () => void;
}) {
	return (
		<Sheet
			open={problem !== undefined}
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<SheetContent size="wide">
				{problem !== undefined && <ProblemDetail problem={problem} listed={listed} />}
			</SheetContent>
		</Sheet>
	);
}

function ProblemDetail({ problem: p, listed }: { problem: StorageProblem; listed: boolean }) {
	const style = problemStyle(p.type);
	return (
		<>
			<SheetHeader>
				<SheetTitle className="truncate font-mono">{p.name}</SheetTitle>
				<SheetDescription>{p.kind === StorageKind.BUCKET ? "Bucket" : "Volume"}</SheetDescription>
			</SheetHeader>
			<SheetBody>
				{!listed && (
					<p role="status" className="m-0 rounded-md bg-panel2 px-3 py-2 text-[13px]">
						This problem is solved or has moved in the list.
					</p>
				)}
				<section className="flex flex-col gap-1.5">
					<h3 className="m-0 text-[15px] font-medium text-warn-fg">{style?.label ?? "Unknown problem"}</h3>
					<p className="m-0 text-[13.5px]">{p.message}</p>
				</section>
				<section className="flex flex-col gap-1.5">
					<h3 className="m-0 text-[12.5px] font-normal text-fg3">Cause from the cluster</h3>
					{p.detail === "" ? (
						<p className="m-0 text-[13.5px] text-fg3">The cluster gave no cause.</p>
					) : (
						<p className="m-0 rounded-md bg-panel2 px-3 py-2 font-mono text-[12px] wrap-anywhere whitespace-pre-wrap">
							{p.detail}
						</p>
					)}
				</section>
				{style !== undefined && (
					<section className="flex flex-col items-start gap-1.5">
						<h3 className="m-0 text-[12.5px] font-normal text-fg3">What to do</h3>
						<p className="m-0 text-[13.5px]">{style.advice}</p>
						<div className="-ml-2.5">
							<DocsButton href={problemDocs(style.alert)} />
						</div>
					</section>
				)}
				<dl className="m-0 grid grid-cols-[repeat(auto-fill,minmax(180px,1fr))] gap-x-6 gap-y-4">
					<Fact label="Since">
						<SystemTime ts={p.since} />
					</Fact>
					<Fact label="Organization">
						<Link to={orgPath(p.orgId)} className={LINK}>
							{p.orgName}
						</Link>
					</Fact>
					<Fact label="Workspace">{p.workspaceName}</Fact>
					<Fact label="Environment">{p.environmentName}</Fact>
					<Fact label="Cluster">
						<Link to={clusterPath(p.clusterId)} className={`${LINK} font-mono`}>
							{p.clusterName}
						</Link>
					</Fact>
					{p.clusterSilentSince !== undefined && (
						<Fact label="Cluster last heard from">
							<SystemTime ts={p.clusterSilentSince} />
						</Fact>
					)}
					<Fact label="Region">
						<span className="font-mono">{p.region}</span>
					</Fact>
				</dl>
			</SheetBody>
		</>
	);
}
