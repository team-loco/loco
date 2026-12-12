import "./splash.css";
import { mountGlobe, type World } from "./mount-globe";

/** Loads the country outlines and draws the globe into `host`; the returned function stops it. */
function mountInto(host: HTMLDivElement | null) {
	if (host === null) return;
	let stop = () => undefined as void;
	let gone = false;
	void import("./world.json").then((module) => {
		if (!gone) stop = mountGlobe(host, module.default as unknown as World);
	});
	return () => {
		gone = true;
		stop();
	};
}

/** The ink globe under the hero; it loads the country outlines after the page. */
export function Globe() {
	return (
		<div className="relative mx-auto mt-9 h-[345px] max-w-[1200px] overflow-hidden [mask-image:linear-gradient(#000_58%,transparent)]">
			<div
				ref={mountInto}
				role="img"
				aria-label="One deploy landing in every region"
				className="absolute top-0 left-1/2 h-[760px] w-[960px] -translate-x-1/2"
			/>
		</div>
	);
}
