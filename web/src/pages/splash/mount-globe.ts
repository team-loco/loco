import { geoDistance, geoGraticule10, geoOrthographic, geoPath } from "d3-geo";
import type { GeometryCollection, MultiPolygon, Polygon, Topology } from "topojson-specification";
import { mesh, merge } from "topojson-client";

const W = 960;
const H = 760;
const CX = 480;
const CY = 430;
const R = 400;
/** City code, latitude, longitude of each region. */
const REGIONS: readonly (readonly [string, number, number])[] = [
	["us-ca-1", 37.4, -121.9],
	["us-va-1", 38.9, -77.4],
	["br-sp-1", -23.5, -46.6],
	["es-md-1", 40.4, -3.7],
	["de-he-1", 50.1, 8.7],
	["za-gp-1", -26.2, 28.0],
	["in-mh-1", 19.1, 72.9],
	["sg-sg-1", 1.35, 103.8],
	["jp-13-1", 35.7, 139.7],
	["au-nsw-1", -33.9, 151.2],
];
const WAVE = 6000;
const STAGGER = 140;
const FLY = 620;
const TAIL = 380;
const SPEED = 5;
const SVG_NS = "http://www.w3.org/2000/svg";

type Rgb = number[];

interface Pin {
	ll: [number, number];
	g: SVGGElement;
	arc: SVGPathElement;
	at: number;
	x: number;
}

/** A streak falling onto the pin, leaning with the globe's turn. */
function streak(x: number, y: number, from: number, to: number): string {
	const sx = x + 70;
	const sy = y - 150;
	const cx = x + 8;
	const cy = y - 70;
	let d = "";
	for (let k = 0; k <= 20; k++) {
		const t = from + ((to - from) * k) / 20;
		const u = 1 - t;
		d += `${k > 0 ? "L" : "M"}${(u * u * sx + 2 * u * t * cx + t * t * x).toFixed(1)},${(u * u * sy + 2 * u * t * cy + t * t * y).toFixed(1)}`;
	}
	return d;
}

function ease(u: number): number {
	return 1 - Math.pow(1 - u, 3);
}

/**
 * An ink globe drawn on a canvas. Every few seconds a deploy lands in each region facing the viewer.
 * Returns a function that stops it.
 */
export type World = Topology<{ countries: GeometryCollection }>;

export function mountGlobe(host: HTMLElement, world: World): () => void {
	const countries = world.objects.countries;
	const land = merge(world, countries.geometries as (MultiPolygon | Polygon)[]);
	const borders = mesh(world, countries, (a, b) => a !== b);
	const graticule = geoGraticule10();
	const dpr = Math.min(2, window.devicePixelRatio || 1);
	host.replaceChildren();
	const canvas = document.createElement("canvas");
	canvas.className = "sp-globe-cv";
	canvas.width = W * dpr;
	canvas.height = H * dpr;
	const overlay = document.createElementNS(SVG_NS, "svg");
	overlay.setAttribute("class", "sp-globe-ov");
	overlay.setAttribute("viewBox", `0 0 ${String(W)} ${String(H)}`);
	overlay.setAttribute("aria-hidden", "true");
	const arcsGroup = document.createElementNS(SVG_NS, "g");
	const pinsGroup = document.createElementNS(SVG_NS, "g");
	overlay.append(arcsGroup, pinsGroup);
	host.append(canvas, overlay);
	const ctx = canvas.getContext("2d");
	if (ctx === null) return () => undefined;
	ctx.scale(dpr, dpr);

	const style = getComputedStyle(host);
	const css = (name: string, fallback: string) => style.getPropertyValue(name).trim() || fallback;
	const rgb = (color: string): Rgb => {
		ctx.fillStyle = "#000";
		ctx.fillStyle = color;
		const resolved = ctx.fillStyle;
		if (typeof resolved !== "string") return [0, 0, 0];
		if (resolved.startsWith("#")) return [1, 3, 5].map((i) => parseInt(resolved.slice(i, i + 2), 16));
		return (resolved.match(/[\d.]+/g) ?? ["0", "0", "0"]).slice(0, 3).map(Number);
	};
	const ink = rgb(css("--fg", "#1b1b1a"));
	const paper = rgb(css("--bg", "#fff"));
	const brand = rgb(css("--brand", "#2455eb"));
	const mix = (c: Rgb, percent: number) => `rgba(${c.join(",")},${String(percent / 100)})`;
	const over = (percent: number) =>
		`rgb(${ink.map((v, i) => Math.round((v * percent) / 100 + (paper[i] ?? 0) * (1 - percent / 100))).join(",")})`;

	// Engraving hatch for land, fixed to the page like ink on paper.
	const tile = document.createElement("canvas");
	tile.width = tile.height = 6 * dpr;
	const tileCtx = tile.getContext("2d");
	let hatch: CanvasPattern | string = over(5);
	if (tileCtx !== null) {
		tileCtx.scale(dpr, dpr);
		tileCtx.strokeStyle = `rgb(${ink.join(",")})`;
		tileCtx.globalAlpha = 0.2;
		tileCtx.lineWidth = 0.6;
		tileCtx.beginPath();
		tileCtx.moveTo(-1, 7);
		tileCtx.lineTo(7, -1);
		tileCtx.moveTo(-1, 1);
		tileCtx.lineTo(1, -1);
		tileCtx.moveTo(5, 7);
		tileCtx.lineTo(7, 5);
		tileCtx.stroke();
		const pattern = ctx.createPattern(tile, "repeat");
		if (pattern !== null) {
			pattern.setTransform(new DOMMatrix().scale(1 / dpr));
			hatch = pattern;
		}
	}

	const projection = geoOrthographic().scale(R).translate([CX, CY]).clipAngle(90).precision(0.4);
	const path = geoPath(projection, ctx);

	const pins: Pin[] = REGIONS.map(([code, lat, lon]) => {
		const g = document.createElementNS(SVG_NS, "g");
		g.setAttribute("class", "sp-g-pin");
		const width = code.length * 6.7 + 14;
		g.innerHTML =
			`<circle r="13" class="sp-g-rip"/><circle r="4.5" class="sp-g-dot"/>` +
			`<g class="sp-g-tag" transform="translate(10,-24)"><rect width="${(width + 16).toFixed(0)}" height="20" rx="6"/>` +
			`<text x="8" y="14">${code}</text>` +
			`<path class="sp-g-ok" d="M${String(width + 1)},10 l3,3 l6,-7"/></g>`;
		pinsGroup.append(g);
		const arc = document.createElementNS(SVG_NS, "path");
		arc.setAttribute("class", "sp-g-arc");
		arcsGroup.append(arc);
		return { ll: [lon, lat], g, arc, at: -1, x: 0 };
	});

	const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
	const start = performance.now();
	let lastWave = -1e9;
	let visible = true;
	let raf = 0;
	const timers = new Set<ReturnType<typeof setTimeout>>();
	const observer = new IntersectionObserver((entries) => {
		visible = entries.some((e) => e.isIntersecting);
		if (visible && raf === 0) raf = requestAnimationFrame(frame);
	});
	observer.observe(host);

	function draw(rotation: number) {
		if (ctx === null) return;
		projection.rotate([rotation, -14]);
		ctx.clearRect(0, 0, W, H);
		const glow = ctx.createRadialGradient(CX, CY, R * 0.9, CX, CY, R * 1.14);
		glow.addColorStop(0, mix(brand, 14));
		glow.addColorStop(1, mix(brand, 0));
		ctx.fillStyle = glow;
		ctx.beginPath();
		ctx.arc(CX, CY, R * 1.14, 0, 7);
		ctx.fill();
		const shade = ctx.createRadialGradient(CX - R * 0.3, CY - R * 0.45, R * 0.1, CX, CY, R);
		shade.addColorStop(0, over(0));
		shade.addColorStop(0.75, over(0));
		shade.addColorStop(1, over(7));
		ctx.fillStyle = shade;
		ctx.beginPath();
		path({ type: "Sphere" });
		ctx.fill();
		ctx.beginPath();
		path(graticule);
		ctx.strokeStyle = mix(ink, 9);
		ctx.lineWidth = 0.6;
		ctx.stroke();
		ctx.beginPath();
		path(land);
		ctx.fillStyle = over(5);
		ctx.fill();
		ctx.fillStyle = hatch;
		ctx.fill();
		ctx.beginPath();
		path(borders);
		ctx.strokeStyle = mix(ink, 22);
		ctx.lineWidth = 0.5;
		ctx.stroke();
		ctx.beginPath();
		path(land);
		ctx.strokeStyle = mix(ink, 80);
		ctx.lineWidth = 0.85;
		ctx.lineJoin = "round";
		ctx.stroke();
		ctx.beginPath();
		path({ type: "Sphere" });
		ctx.strokeStyle = mix(ink, 75);
		ctx.lineWidth = 1.4;
		ctx.stroke();
	}

	function frame(now: number) {
		raf = 0;
		const elapsed = reduce ? 0 : now - start;
		const rotation = 40 - (elapsed / 1000) * SPEED;
		draw(rotation);
		const center: [number, number] = [-rotation, 14];
		if (!reduce && elapsed - lastWave > WAVE) {
			lastWave = elapsed;
			let k = 0;
			pins
				.filter((p) => geoDistance(p.ll, center) < 1.25)
				.toSorted((a, b) => a.x - b.x)
				.forEach((p) => {
					p.at = elapsed + 500 + k++ * STAGGER;
				});
		}
		for (const p of pins) {
			const dist = geoDistance(p.ll, center);
			const [x = 0, y = 0] = projection(p.ll) ?? [];
			p.x = x;
			const vis = dist < 1.5 ? Math.min(1, (1.5 - dist) / 0.18) : 0;
			p.g.setAttribute("transform", `translate(${x.toFixed(1)},${y.toFixed(1)})`);
			p.g.style.opacity = String(vis);
			if (vis === 0) p.g.classList.remove("live");
			const e = reduce ? 1e9 : elapsed - p.at;
			if (p.at < 0 || e < 0 || e > FLY + TAIL || vis === 0) {
				p.arc.setAttribute("d", "");
				if (reduce && vis > 0) p.g.classList.add("live");
				continue;
			}
			const head = ease(Math.min(1, e / FLY));
			const tail = e > FLY ? ease((e - FLY) / TAIL) : 0;
			p.arc.setAttribute("d", streak(x, y, tail, head));
			if (e >= FLY && !p.g.classList.contains("hit")) {
				p.g.classList.add("hit", "live");
				timers.add(
					setTimeout(() => {
						p.g.classList.remove("hit");
					}, 900),
				);
			}
		}
		if (!reduce && visible) raf = requestAnimationFrame(frame);
	}
	raf = requestAnimationFrame(frame);
	return () => {
		cancelAnimationFrame(raf);
		for (const timer of timers) clearTimeout(timer);
		observer.disconnect();
		host.replaceChildren();
	};
}
