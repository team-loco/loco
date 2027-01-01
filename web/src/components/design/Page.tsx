import { useId, type ReactNode } from "react";

import { Skeleton } from "@/components/design/Skeleton";
import { cn } from "@/lib/utils";

export function Page({ className, children }: { className?: string; children: ReactNode }) {
	return (
		<div
			className={cn(
				"mx-auto flex w-full max-w-[1240px] min-w-0 flex-col gap-[22px] px-[clamp(16px,4vw,48px)] pt-7 pb-24",
				className,
			)}
		>
			{children}
		</div>
	);
}

export function PageLoading() {
	return (
		<Page>
			<div data-slot="page-loader" role="status" aria-busy aria-label="Loading" className="contents">
				<Skeleton className="h-8 w-56" />
				<Skeleton className="h-64 w-full rounded-card" />
			</div>
		</Page>
	);
}

/** The body of a list page until its first answer: table-row bars to sit inside a Section, invisible for the first 300 ms. */
export function ListLoading({ rows = 5 }: { rows?: number }) {
	return (
		<div data-slot="list-loader" role="status" aria-busy aria-label="Loading" className="px-5">
			{Array.from({ length: rows }, (_, i) => (
				<div key={i} className="flex h-[52px] items-center border-b border-line2 last:border-b-0">
					<Skeleton className="h-3 w-full" />
				</div>
			))}
		</div>
	);
}

export function PageHeader({
	title,
	children,
	actions,
}: {
	title: ReactNode;
	children?: ReactNode;
	actions?: ReactNode;
}) {
	return (
		<div className="flex flex-wrap items-end gap-4">
			<h1 className="m-0 flex items-center gap-3 text-[28px] leading-[1.15] font-normal tracking-[-0.03em]">{title}</h1>
			{children}
			<div className="flex-1" />
			{actions}
		</div>
	);
}

const CARD = "min-w-0 rounded-card bg-panel";

export function Section({
	id,
	title,
	count,
	meta,
	actions,
	filters,
	search,
	card = true,
	loading = false,
	className,
	bodyClassName,
	children,
}: {
	id?: string;
	title?: ReactNode;
	count?: ReactNode;
	meta?: ReactNode;
	actions?: ReactNode;
	filters?: ReactNode;
	search?: ReactNode;
	card?: boolean;
	/** The first answer is pending: the card is laid out at once and fades in after 300 ms. */
	loading?: boolean;
	className?: string;
	bodyClassName?: string;
	children?: ReactNode;
}) {
	const headingId = useId();
	const scrollToHash = (node: HTMLElement | null) => {
		if (node !== null && id !== undefined && window.location.hash === `#${id}`) node.scrollIntoView();
	};
	const body = (
		<>
			{(filters !== undefined || search !== undefined) && (
				<div className="flex flex-wrap items-center gap-2.5 px-5 pt-3.5 pb-2.5">
					{filters}
					{search !== undefined && (
						<div className="ml-auto max-w-[280px] flex-[1_1_160px] max-sm:max-w-none">{search}</div>
					)}
				</div>
			)}
			<div className={bodyClassName}>{children}</div>
		</>
	);
	if (title === undefined)
		return (
			<section id={id} ref={scrollToHash} className={cn(CARD, loading && "reveal-late", className)}>
				{body}
			</section>
		);
	return (
		<section
			id={id}
			ref={scrollToHash}
			aria-labelledby={headingId}
			className={cn("flex min-w-0 flex-col gap-2.5", className)}
		>
			<div className="flex flex-wrap items-start gap-3">
				{/* Facts wrap under the title; actions are centred on its first line. */}
				<div className="flex min-w-40 flex-1 flex-wrap items-baseline gap-3 pt-1.5">
					{/* A line as tall as an action, taking the room of a plain one. */}
					<h2
						id={headingId}
						className="-my-[3.5px] flex items-baseline gap-2 text-[18px] leading-[34px] font-normal tracking-[-0.02em]"
					>
						{title}
					</h2>
					{count !== undefined && <span className="font-mono text-[12.5px] text-fg3">{count}</span>}
					{meta !== undefined && <span className="text-[12.5px] text-fg3">{meta}</span>}
				</div>
				{actions !== undefined && (
					<div className="mt-[2.5px] ml-auto flex min-h-8.5 flex-wrap items-center justify-end gap-2">{actions}</div>
				)}
			</div>
			{card ? <div className={cn(CARD, "flex flex-col", loading && "reveal-late")}>{body}</div> : children}
		</section>
	);
}
