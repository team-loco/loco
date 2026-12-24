import { useRef, useState, type ReactNode } from "react";
import { toast } from "@/lib/toast";

/** What the toast says once the text is copied; a function reads what loaded with a promised text. */
type ToastText = ReactNode | (() => ReactNode);

export function useCopy(
	resetMs = 1200,
): [string | null, (key: string, text: string | Promise<string>, toastText?: ToastText, description?: string) => void] {
	const [copied, setCopied] = useState<string | null>(null);
	const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
	const copy = async (key: string, text: string | Promise<string>, toastText?: ToastText, description?: string) => {
		try {
			// navigator.clipboard is undefined outside secure contexts, so the call itself can throw.
			// Safari accepts a write only during the click, so text still loading goes in as a promise.
			await (typeof text === "string"
				? navigator.clipboard.writeText(text)
				: navigator.clipboard.write([new ClipboardItem({ "text/plain": text })]));
		} catch {
			// Whoever loads the text reports its failure.
			if (
				typeof text !== "string" &&
				(await text.then(
					() => false,
					() => true,
				))
			)
				return;
			toast.error("Couldn't copy. Allow clipboard access or copy it by hand.");
			return;
		}
		const message = typeof toastText === "function" ? toastText() : toastText;
		if (message !== undefined) toast.success(message, description === undefined ? {} : { description });
		setCopied(key);
		if (timerRef.current !== null) clearTimeout(timerRef.current);
		timerRef.current = setTimeout(() => {
			setCopied(null);
		}, resetMs);
	};
	return [
		copied,
		(key, text, toastText, description) => {
			void copy(key, text, toastText, description);
		},
	];
}
