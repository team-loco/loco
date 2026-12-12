/** Both lines of an edge: the line and the dashes that move along it when its flow is lit. */
function Edge({ flow, d }: { flow: string; d: string }) {
	return (
		<>
			<path className={`a-e ${flow}`} d={d} />
			<path className={`a-flow ${flow}`} d={d} />
		</>
	);
}

interface NodeSpec {
	key: string;
	x: number;
	y: number;
	w: number;
	h: number;
	title: string;
	sub?: string;
	/** Distance from the box's top to the title's baseline. */
	titleY?: number;
}

const NODES: readonly NodeSpec[] = [
	{ key: "you", x: 20, y: 70, w: 150, h: 50, title: "loco CLI", sub: "and dashboard" },
	{ key: "users", x: 20, y: 450, w: 150, h: 50, title: "your users", sub: "browsers, clients" },
	{ key: "dns", x: 290, y: 450, w: 150, h: 50, title: "DNS", sub: "A records per region" },
	{ key: "api", x: 270, y: 80, w: 125, h: 48, title: "api", sub: "ConnectRPC" },
	{ key: "dash", x: 410, y: 80, w: 125, h: 48, title: "dashboard", titleY: 28 },
	{ key: "pg", x: 270, y: 146, w: 125, h: 48, title: "postgres", sub: "platform state" },
	{ key: "bao", x: 410, y: 146, w: 125, h: 48, title: "openbao", sub: "transit keys" },
	{ key: "reg", x: 270, y: 212, w: 125, h: 48, title: "registry", sub: "images" },
	{ key: "obs", x: 410, y: 212, w: 125, h: 48, title: "obs-proxy", sub: "OTLP ingest" },
	{ key: "ch", x: 410, y: 278, w: 125, h: 48, title: "clickhouse", sub: "telemetry store" },
	{ key: "agent", x: 660, y: 80, w: 140, h: 48, title: "agent", sub: "one per cluster" },
	{ key: "ctl", x: 820, y: 80, w: 140, h: 48, title: "controller", sub: "Application to pods" },
	{ key: "build", x: 660, y: 146, w: 140, h: 48, title: "builder", sub: "BuildKit" },
	{ key: "otel", x: 820, y: 146, w: 140, h: 48, title: "collectors", sub: "OpenTelemetry" },
	{ key: "gw", x: 660, y: 450, w: 140, h: 50, title: "envoy gateway", sub: "TLS, routing" },
];

function Node({ node }: { node: NodeSpec }) {
	const { key, x, y, w, h, title, sub, titleY = 21 } = node;
	return (
		<g className={`a-n n-${key}`}>
			<rect x={x} y={y} width={w} height={h} rx="7" />
			<text x={x + 12} y={y + titleY} className="a-t">
				{title}
			</text>
			{sub !== undefined && (
				<text x={x + 12} y={y + 36} className="a-s">
					{sub}
				</text>
			)}
		</g>
	);
}

export function ArchDiagram() {
	return (
		<svg
			className="sp-arch block h-auto w-full"
			viewBox="0 0 1000 600"
			role="img"
			aria-label="Loco architecture: control plane and a worker cluster"
		>
			<rect className="a-f cpf" x="250" y="30" width="305" height="316" rx="12" />
			<text x="252" y="20" className="a-ft">
				control plane
			</text>
			<rect className="a-f wk ghost" x="652" y="38" width="340" height="540" rx="12" />
			<rect className="a-f wk ghost" x="646" y="34" width="340" height="540" rx="12" />
			<rect className="a-f wk" x="640" y="30" width="340" height="540" rx="12" />
			<text x="642" y="20" className="a-ft">
				worker cluster, us-va-1
			</text>
			<g className="a-n n-pods">
				<rect x="812" y="340" width="156" height="200" rx="9" />
				<text x="824" y="362" className="a-t">
					your app
				</text>
				<rect className="a-pod" x="824" y="396" width="132" height="34" rx="6" />
				<text x="836" y="417" className="a-s">
					pod
				</text>
				<rect className="a-pod" x="824" y="440" width="132" height="34" rx="6" />
				<text x="836" y="461" className="a-s">
					pod
				</text>
				<rect className="a-pod" x="824" y="484" width="132" height="34" rx="6" />
				<text x="836" y="505" className="a-s">
					pod
				</text>
			</g>
			<g className="a-down">
				<text x="402" y="200" textAnchor="middle" className="a-dt">
					control plane down
				</text>
				<text x="402" y="220" textAnchor="middle" className="a-ds">
					deploys wait
				</text>
			</g>
			<g className="a-keep">
				<text x="540" y="520" textAnchor="middle" className="a-dt keep">
					still serving
				</text>
			</g>
			<Edge flow="f-request" d="M170,475L290,475" />
			<Edge flow="f-request" d="M440,475L660,475" />
			<text x="550" y="466" className="a-l f-request" textAnchor="middle">
				to the region&apos;s gateway
			</text>
			<Edge flow="f-request" d="M800,475L812,475" />
			<Edge flow="f-deploy" d="M170,95L270,104" />
			<text x="220" y="88" className="a-l f-deploy" textAnchor="middle">
				ConnectRPC
			</text>
			<Edge flow="f-deploy f-secret" d="M395,66L395,56L730,56L730,80" />
			<text x="562" y="48" className="a-l f-deploy f-secret" textAnchor="middle">
				Sync stream: placements, heartbeats
			</text>
			<Edge flow="f-deploy f-secret" d="M800,104L820,104" />
			<Edge flow="f-deploy f-secret" d="M940,128L940,340" />
			<text x="948" y="236" className="a-l f-deploy f-secret" textAnchor="start">
				apply
			</text>
			<Edge flow="f-deploy" d="M660,170L600,170L600,203L332,203L332,212" />
			<text x="618" y="188" className="a-l f-deploy" textAnchor="start">
				push image
			</text>
			<Edge flow="f-deploy" d="M332,260L332,380L820,380" />
			<text x="575" y="372" className="a-l f-deploy" textAnchor="middle">
				pull, per-workspace credential
			</text>
			<Edge flow="f-telemetry" d="M890,340L890,194" />
			<text x="898" y="300" className="a-l f-telemetry" textAnchor="start">
				stdout, OTLP
			</text>
			<Edge flow="f-telemetry" d="M820,180L630,180L630,248L535,248" />
			<text x="636" y="262" className="a-l f-telemetry" textAnchor="start">
				OTLP/HTTP, signed token
			</text>
			<Edge flow="f-telemetry" d="M472,260L472,278" />
			<Edge flow="f-telemetry" d="M410,312L250,312L250,116L270,116" />
			<text x="216" y="300" className="a-l f-telemetry" textAnchor="middle">
				queries
			</text>
			<Edge flow="f-secret" d="M410,170L395,128" />
			{NODES.map((node) => (
				<Node key={node.key} node={node} />
			))}
		</svg>
	);
}
