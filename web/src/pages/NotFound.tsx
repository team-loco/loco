import { LayoutGridIcon } from "lucide-react";
import { Component, type ComponentProps, type ReactNode } from "react";
import { Link, useLocation } from "react-router";

import { PageTitle } from "@/components/PageTitle";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { LocoLogo } from "@/components/design/LocoLogo";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { PageNotFound } from "@/lib/not-found";
import { workspacePath } from "@/lib/routes";

function DashboardLink({
	unknownWorkspace,
	staticPage,
	children,
	...props
}: ComponentProps<"a"> & { unknownWorkspace: boolean; staticPage: boolean }) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const to =
		!unknownWorkspace && activeOrgId !== null && activeWorkspaceId !== null
			? workspacePath(activeOrgId, activeWorkspaceId)
			: "/dashboard";
	return staticPage ? (
		<a href={to} {...props}>
			{children}
		</a>
	) : (
		<Link to={to} {...props}>
			{children}
		</Link>
	);
}

function MissingPath() {
	const { pathname, search } = useLocation();
	return (
		<span className="max-w-full truncate rounded-[7px] border border-line2 bg-panel2 px-2.5 py-1 font-mono text-[15px] text-fg2">
			{pathname + search}
		</span>
	);
}

/**
 * `staticPage` renders the page for the 404 file the static server returns for missing files and unknown
 * documentation paths, built by build.ts. That file runs no script and has no router, so it leaves out the
 * missing path. It embeds the logo because /logo.svg does not exist on the documentation host.
 */
export function NotFound({
	unknownWorkspace = false,
	staticPage,
}: {
	unknownWorkspace?: boolean;
	staticPage?: { logoUrl: string };
}) {
	const isStatic = staticPage !== undefined;

	return (
		<main className="flex min-h-dvh flex-col bg-background text-foreground">
			<PageTitle title="Page not found" />
			<header className="flex justify-center px-[clamp(16px,3vw,28px)] pt-5">
				<DashboardLink
					unknownWorkspace={unknownWorkspace}
					staticPage={isStatic}
					aria-label="Loco dashboard"
					className="inline-flex h-8 items-center rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
				>
					<LocoLogo className="w-[46px]" src={staticPage?.logoUrl} />
				</DashboardLink>
			</header>
			<div className="flex flex-1 items-center justify-center px-4 pb-14">
				<EmptyHero
					art={!isStatic && <MissingPath />}
					title="Page not found"
					className="w-full max-w-[560px] bg-transparent py-10"
				>
					<div className="mt-1.5 flex flex-wrap justify-center gap-2">
						<Button
							variant="outline"
							nativeButton={false}
							render={<DashboardLink unknownWorkspace={unknownWorkspace} staticPage={isStatic} />}
						>
							<LayoutGridIcon className="text-fg3" aria-hidden />
							Go to dashboard
						</Button>
					</div>
				</EmptyHero>
			</div>
		</main>
	);
}

interface BoundaryState {
	path: string;
	error: Error | null;
}

export class NotFoundBoundary extends Component<{ path: string; children: ReactNode }, BoundaryState> {
	override state: BoundaryState = { path: this.props.path, error: null };

	static getDerivedStateFromProps(props: { path: string }, state: BoundaryState): Partial<BoundaryState> | null {
		return props.path === state.path ? null : { path: props.path, error: null };
	}

	static getDerivedStateFromError(error: unknown): Partial<BoundaryState> {
		return { error: error instanceof Error ? error : new Error(String(error)) };
	}

	override render(): ReactNode {
		if (this.state.error === null) return this.props.children;
		if (this.state.error instanceof PageNotFound) return <NotFound />;
		throw this.state.error;
	}
}
