import { createRouterTransport } from "@connectrpc/connect";
import { TransportProvider } from "@connectrpc/connect-query";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState } from "react";

import { Sheet } from "@/components/design/Sheet";
import { ObsContext, type ObsContextValue } from "@/pages/observability/context";
import { traceServiceLabel } from "@/pages/observability/trace-service";
import { TraceColors } from "@/pages/observability/trace-viewer/TraceColors";
import { TraceHeader } from "@/pages/observability/trace-viewer/TraceHeader";
import { TraceLogs } from "@/pages/observability/trace-viewer/TraceLogs";
import { useTraceZoom } from "@/pages/observability/trace-viewer/useTraceZoom";
import type { TraceLinks } from "@/pages/observability/traces";

import { demoTrace } from "./trace-fixture";

const NO_LINKS: TraceLinks = { linkedFrom: [], linkedFromTruncated: false, linkedTo: [], linkedToTruncated: false };
const NOTHING = () => undefined;

/** The viewer reads its telemetry scope from the observability pages; this one has a single trace and no workspace. */
const SCOPE: ObsContextValue = {
	orgId: "",
	workspaceId: "demo",
	installation: false,
	embedded: true,
	environmentId: "demo",
	environmentLoading: false,
	view: "traces",
	resources: [],
	resourcesLoading: false,
	noResources: false,
	scopedResourceIds: null,
	resourceByName: new Map(),
	resourceById: new Map(),
	maxMs: 0,
	range: { kind: "relative", spanMs: 3_600_000 },
	setRange: NOTHING,
	tokens: [],
	text: "",
	setQuery: NOTHING,
	goTo: NOTHING,
	refreshedAt: 0,
	refreshing: false,
	refresh: NOTHING,
};

function Viewer({ trace }: { trace: ReturnType<typeof demoTrace>["trace"] }) {
	const { zoom, change: setZoom, drawerRef } = useTraceZoom();
	const [pinned, setPinned] = useState<string | null>(null);
	const [hovered, setHovered] = useState<string | null>(null);
	const [selectedId, setSelectedId] = useState(trace.root.spanId);
	const [spanTab, setSpanTab] = useState({ spanId: "", tab: "Attributes" });
	const highlight = hovered ?? pinned;
	const selected = trace.spans.find((span) => span.spanId === selectedId) ?? trace.root;
	return (
		<TraceColors trace={trace}>
			<div ref={drawerRef} className="flex min-h-0 flex-col min-[1100px]:h-full">
				<TraceHeader
					trace={trace}
					traceId={trace.id}
					arriving={false}
					highlight={highlight}
					pinned={pinned}
					onHover={setHovered}
					onPin={setPinned}
					links={NO_LINKS}
					onLinks={NOTHING}
				/>
				<div className="flex min-h-0 flex-1 flex-col min-[1100px]:overflow-hidden">
					<TraceLogs
						trace={trace}
						links={NO_LINKS}
						selected={selected}
						missing={false}
						select={(span) => {
							setSelectedId(span.spanId);
						}}
						label={traceServiceLabel}
						zoom={zoom}
						onZoom={setZoom}
						highlight={highlight}
						spanTab={spanTab.spanId === selected.spanId ? spanTab.tab : "Attributes"}
						onSpanTab={(tab) => {
							setSpanTab({ spanId: selected.spanId, tab });
						}}
					/>
				</div>
			</div>
		</TraceColors>
	);
}

/** The real trace viewer, reading one fixture trace and its logs from an in-memory API. */
export function TraceDemo() {
	const [{ trace, client, transport }] = useState(() => {
		const demo = demoTrace(Date.now());
		return {
			trace: demo.trace,
			client: new QueryClient({ defaultOptions: { queries: { retry: false } } }),
			transport: createRouterTransport(({ service }) => {
				service(ObservabilityService, { queryLogs: () => ({ entries: demo.logs }) });
			}),
		};
	});
	return (
		<TransportProvider transport={transport}>
			<QueryClientProvider client={client}>
				<ObsContext value={SCOPE}>
					{/* The header's title and description belong to a dialog root; this one never opens a sheet. */}
					<Sheet open modal={false}>
						<Viewer trace={trace} />
					</Sheet>
				</ObsContext>
			</QueryClientProvider>
		</TransportProvider>
	);
}
