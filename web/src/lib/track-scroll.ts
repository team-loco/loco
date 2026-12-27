/** Where a scroller stands along one side: start, middle or end while its content overflows. */
function mark(container: HTMLElement, name: string, at: number, max: number) {
	if (max <= 1) container.removeAttribute(name);
	else {
		const inside = at > 0 ? "middle" : "start";
		container.setAttribute(name, at >= max - 1 ? "end" : inside);
	}
}

/** Marks a scroller with `data-scroll` for its width and `data-scroll-y` for its height. */
export function trackScroll(container: HTMLElement | null) {
	if (container === null) return;
	const update = () => {
		const { scrollLeft, scrollTop, scrollWidth, scrollHeight, clientWidth, clientHeight } = container;
		mark(container, "data-scroll", scrollLeft, scrollWidth - clientWidth);
		mark(container, "data-scroll-y", scrollTop, scrollHeight - clientHeight);
	};
	update();
	const observer = new ResizeObserver(update);
	observer.observe(container);
	if (container.firstElementChild !== null) observer.observe(container.firstElementChild);
	const head = container.querySelector("[data-slot=table-header] > tr");
	if (head !== null) observer.observe(head);
	container.addEventListener("scroll", update, { passive: true });
	return () => {
		observer.disconnect();
		container.removeEventListener("scroll", update);
	};
}
