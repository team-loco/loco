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
			<path className="a-e f-request" d="M170,475L290,475" />
			<path className="a-flow f-request" d="M170,475L290,475" />
			<path className="a-e f-request" d="M440,475L660,475" />
			<path className="a-flow f-request" d="M440,475L660,475" />
			<text x="550" y="466" className="a-l f-request" textAnchor="middle">
				to the region&apos;s gateway
			</text>
			<path className="a-e f-request" d="M800,475L812,475" />
			<path className="a-flow f-request" d="M800,475L812,475" />
			<path className="a-e f-deploy" d="M170,95L270,104" />
			<path className="a-flow f-deploy" d="M170,95L270,104" />
			<text x="220" y="88" className="a-l f-deploy" textAnchor="middle">
				ConnectRPC
			</text>
			<path className="a-e f-deploy f-secret" d="M395,66L395,56L730,56L730,80" />
			<path className="a-flow f-deploy f-secret" d="M395,66L395,56L730,56L730,80" />
			<text x="562" y="48" className="a-l f-deploy f-secret" textAnchor="middle">
				Sync stream: placements, heartbeats
			</text>
			<path className="a-e f-deploy f-secret" d="M800,104L820,104" />
			<path className="a-flow f-deploy f-secret" d="M800,104L820,104" />
			<path className="a-e f-deploy f-secret" d="M940,128L940,340" />
			<path className="a-flow f-deploy f-secret" d="M940,128L940,340" />
			<text x="948" y="236" className="a-l f-deploy f-secret" textAnchor="start">
				apply
			</text>
			<path className="a-e f-deploy" d="M660,170L600,170L600,203L332,203L332,212" />
			<path className="a-flow f-deploy" d="M660,170L600,170L600,203L332,203L332,212" />
			<text x="618" y="188" className="a-l f-deploy" textAnchor="start">
				push image
			</text>
			<path className="a-e f-deploy" d="M332,260L332,380L820,380" />
			<path className="a-flow f-deploy" d="M332,260L332,380L820,380" />
			<text x="575" y="372" className="a-l f-deploy" textAnchor="middle">
				pull, per-workspace credential
			</text>
			<path className="a-e f-telemetry" d="M890,340L890,194" />
			<path className="a-flow f-telemetry" d="M890,340L890,194" />
			<text x="898" y="300" className="a-l f-telemetry" textAnchor="start">
				stdout, OTLP
			</text>
			<path className="a-e f-telemetry" d="M820,180L630,180L630,248L535,248" />
			<path className="a-flow f-telemetry" d="M820,180L630,180L630,248L535,248" />
			<text x="636" y="262" className="a-l f-telemetry" textAnchor="start">
				OTLP/HTTP, signed token
			</text>
			<path className="a-e f-telemetry" d="M472,260L472,278" />
			<path className="a-flow f-telemetry" d="M472,260L472,278" />
			<path className="a-e f-telemetry" d="M410,312L250,312L250,116L270,116" />
			<path className="a-flow f-telemetry" d="M410,312L250,312L250,116L270,116" />
			<text x="216" y="300" className="a-l f-telemetry" textAnchor="middle">
				queries
			</text>
			<path className="a-e f-secret" d="M410,170L395,128" />
			<path className="a-flow f-secret" d="M410,170L395,128" />
			<g className="a-n n-you">
				<rect x="20" y="70" width="150" height="50" rx="7" />
				<text x="32" y="91" className="a-t">
					loco CLI
				</text>
				<text x="32" y="106" className="a-s">
					and dashboard
				</text>
			</g>
			<g className="a-n n-users">
				<rect x="20" y="450" width="150" height="50" rx="7" />
				<text x="32" y="471" className="a-t">
					your users
				</text>
				<text x="32" y="486" className="a-s">
					browsers, clients
				</text>
			</g>
			<g className="a-n n-dns">
				<rect x="290" y="450" width="150" height="50" rx="7" />
				<text x="302" y="471" className="a-t">
					DNS
				</text>
				<text x="302" y="486" className="a-s">
					A records per region
				</text>
			</g>
			<g className="a-n n-api">
				<rect x="270" y="80" width="125" height="48" rx="7" />
				<text x="282" y="101" className="a-t">
					api
				</text>
				<text x="282" y="116" className="a-s">
					ConnectRPC
				</text>
			</g>
			<g className="a-n n-dash">
				<rect x="410" y="80" width="125" height="48" rx="7" />
				<text x="422" y="108.0" className="a-t">
					dashboard
				</text>
			</g>
			<g className="a-n n-pg">
				<rect x="270" y="146" width="125" height="48" rx="7" />
				<text x="282" y="167" className="a-t">
					postgres
				</text>
				<text x="282" y="182" className="a-s">
					platform state
				</text>
			</g>
			<g className="a-n n-bao">
				<rect x="410" y="146" width="125" height="48" rx="7" />
				<text x="422" y="167" className="a-t">
					openbao
				</text>
				<text x="422" y="182" className="a-s">
					transit keys
				</text>
			</g>
			<g className="a-n n-reg">
				<rect x="270" y="212" width="125" height="48" rx="7" />
				<text x="282" y="233" className="a-t">
					registry
				</text>
				<text x="282" y="248" className="a-s">
					images
				</text>
			</g>
			<g className="a-n n-obs">
				<rect x="410" y="212" width="125" height="48" rx="7" />
				<text x="422" y="233" className="a-t">
					obs-proxy
				</text>
				<text x="422" y="248" className="a-s">
					OTLP ingest
				</text>
			</g>
			<g className="a-n n-ch">
				<rect x="410" y="278" width="125" height="48" rx="7" />
				<text x="422" y="299" className="a-t">
					clickhouse
				</text>
				<text x="422" y="314" className="a-s">
					telemetry store
				</text>
			</g>
			<g className="a-n n-agent">
				<rect x="660" y="80" width="140" height="48" rx="7" />
				<text x="672" y="101" className="a-t">
					agent
				</text>
				<text x="672" y="116" className="a-s">
					one per cluster
				</text>
			</g>
			<g className="a-n n-ctl">
				<rect x="820" y="80" width="140" height="48" rx="7" />
				<text x="832" y="101" className="a-t">
					controller
				</text>
				<text x="832" y="116" className="a-s">
					Application to pods
				</text>
			</g>
			<g className="a-n n-build">
				<rect x="660" y="146" width="140" height="48" rx="7" />
				<text x="672" y="167" className="a-t">
					builder
				</text>
				<text x="672" y="182" className="a-s">
					BuildKit
				</text>
			</g>
			<g className="a-n n-otel">
				<rect x="820" y="146" width="140" height="48" rx="7" />
				<text x="832" y="167" className="a-t">
					collectors
				</text>
				<text x="832" y="182" className="a-s">
					OpenTelemetry
				</text>
			</g>
			<g className="a-n n-gw">
				<rect x="660" y="450" width="140" height="50" rx="7" />
				<text x="672" y="471" className="a-t">
					envoy gateway
				</text>
				<text x="672" y="486" className="a-s">
					TLS, routing
				</text>
			</g>
		</svg>
	);
}
