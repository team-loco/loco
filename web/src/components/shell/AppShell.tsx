import { useQueryClient } from "@tanstack/react-query";
import { Suspense, useEffect, useState, type Dispatch, type ReactNode } from "react";
import { useLocation } from "react-router";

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

function PageShown({ onShown }: { onShown: Dispatch<boolean> }) {
	useEffect(() => {
		onShown(true);
	}, [onShown]);
	return null;
}

// Shows the placeholder while the code of the page being opened downloads slowly. The page that was open stays
// covered until the router has committed the new one, so it does not reappear between the two. When the router
// commits the new address before its page, the cover has nothing to wait for and ends shortly after the download.
const COVER_END_MS = 500;

function PageSlot({ children }: { children: ReactNode }) {
	const slow = useSlowPageLoad();
	const { key } = useLocation();
	const [shown, setShown] = useState(false);
	const [coveredKey, setCoveredKey] = useState<string | null>(null);
	if (slow && shown && coveredKey === null) setCoveredKey(key);
	if (!slow && coveredKey !== null && coveredKey !== key) setCoveredKey(null);
	useEffect(() => {
		if (slow || coveredKey === null) return;
		const timer = setTimeout(() => {
			setCoveredKey(null);
		}, COVER_END_MS);
		return () => {
			clearTimeout(timer);
		};
	}, [slow, coveredKey]);
	return (
		<Suspense fallback={<PageLoading />}>
			<PageShown onShown={setShown} />
			{slow || coveredKey !== null ? <PageLoading /> : children}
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
