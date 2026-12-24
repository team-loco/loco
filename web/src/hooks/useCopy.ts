import { useRef, useState, type ReactNode } from "react";
import { toast } from "@/lib/toast";

export function useCopy(
	resetMs = 1200,
): [string | null, (key: string, text: string | Promise<string>, toastText?: ReactNode, description?: string) => void] {
	const [copied, setCopied] = useState<string | null>(null);
	const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
	const copy = async (key: string, text: string | Promise<string>, toastText?: ReactNode, description?: string) => {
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
		if (toastText !== undefined) toast.success(toastText, description === undefined ? {} : { description });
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
