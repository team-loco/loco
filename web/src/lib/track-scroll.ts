/** Marks a sideways scroller with `data-scroll` (start, middle or end) while its content overflows. */
export function trackScroll(container: HTMLElement | null) {
	if (container === null) return;
	const update = () => {
		const max = container.scrollWidth - container.clientWidth;
		if (max <= 1) container.removeAttribute("data-scroll");
		else
			container.setAttribute(
				"data-scroll",
				container.scrollLeft >= max - 1 ? "end" : container.scrollLeft > 0 ? "middle" : "start",
			);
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
