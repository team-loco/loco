import { useQueryClient } from "@tanstack/react-query";
import { Suspense, useEffect, type ReactNode } from "react";

import { PageLoading } from "@/components/design/Page";
import { SidebarInset, SidebarProvider } from "@/components/design/Sidebar";
import { TooltipProvider } from "@/components/design/Tooltip";
import { preloadRemainingPages, useSlowPageLoad } from "@/lib/lazy-pages";
import { useStoredValue } from "@/lib/useStorage";

import { AppSidebar } from "./AppSidebar";
import { OfflineNotice } from "./OfflineNotice";
import { SuspensionBanner } from "./SuspensionBanner";
import { TopBar } from "./TopBar";
import { usePrefetchOnHover } from "./usePrefetchOnHover";

// The old page stays mounted, hidden, while the placeholder shows.
function PageSlot({ children }: { children: ReactNode }) {
	const slow = useSlowPageLoad();
	return (
		<Suspense fallback={<PageLoading />}>
			{slow && <PageLoading />}
			<div className={slow ? "hidden" : "contents"}>{children}</div>
		</Suspense>
	);
}

export function AppShell({ children }: { children: ReactNode }) {
	const [sidebar, setSidebar] = useStoredValue("loco-sidebar", "open");
	usePrefetchOnHover();
	const queryClient = useQueryClient();
	// Not at module scope: signed-out visitors on the sign-in page must not download the pages.
	useEffect(() => {
		const stop = new AbortController();
		void preloadRemainingPages(stop.signal, queryClient);
		return () => {
			stop.abort();
		};
	}, [queryClient]);
	return (
		<TooltipProvider>
			<SidebarProvider
				open={sidebar !== "closed"}
				onOpenChange={(open) => {
					setSidebar(open ? "open" : "closed");
				}}
			>
				<AppSidebar />
				<SidebarInset>
					<TopBar />
					<OfflineNotice />
					<SuspensionBanner />
					<div className="isolate flex min-w-0 flex-1 flex-col">
						<PageSlot>{children}</PageSlot>
					</div>
				</SidebarInset>
			</SidebarProvider>
		</TooltipProvider>
	);
}
