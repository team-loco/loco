import { useEffect, useRef } from "react";

export function useSearchShortcut(enabled = true) {
	const inputRef = useRef<HTMLInputElement>(null);
	useEffect(() => {
		if (!enabled) return;
		const onKeyDown = (event: KeyboardEvent) => {
			if (event.defaultPrevented || event.isComposing) return;
			if (event.key !== "/") return;
			const modified = event.metaKey || event.ctrlKey || event.altKey || event.shiftKey;
			if (modified) return;
			if (
				event.target instanceof Element &&
				event.target.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"])')
			)
				return;
			if (document.querySelector('[role="dialog"], [role="alertdialog"], [aria-modal="true"]')) return;
			const input = inputRef.current;
			if (!input || input.disabled) return;
			event.preventDefault();
			input.focus();
		};
		window.addEventListener("keydown", onKeyDown);
		return () => {
			window.removeEventListener("keydown", onKeyDown);
		};
	}, [enabled]);
	return inputRef;
}
