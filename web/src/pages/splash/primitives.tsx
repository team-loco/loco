import { ArrowRight } from "lucide-react";
import type { ReactNode } from "react";

import { cn } from "@/lib/utils";

export function Wrap({ className, children }: { className?: string | undefined; children: ReactNode }) {
	return <div className={cn("mx-auto w-full max-w-[1160px] px-4 sm:px-7", className)}>{children}</div>;
}

export function Section({
	id,
	label,
	className,
	children,
}: {
	id?: string | undefined;
	label?: string | undefined;
	className?: string | undefined;
	children: ReactNode;
}) {
	return (
		<section id={id} aria-label={label} className={cn("scroll-mt-20 pt-[110px]", className)}>
			<Wrap>{children}</Wrap>
		</section>
	);
}

export function Eyebrow({ children }: { children: string }) {
	return <span className="block text-[13.5px] leading-[22.5px] font-medium text-brand">{children}</span>;
}

export function SectionTitle({ children, className }: { children: ReactNode; className?: string | undefined }) {
	return (
		<h2
			className={cn(
				"mt-2.5 mb-0 max-w-[760px] text-[clamp(34px,4.4vw,56px)] leading-[1.02] font-medium tracking-[-0.045em] text-balance",
				className,
			)}
		>
			{children}
		</h2>
	);
}

export function Sub({ children, className }: { children: ReactNode; className?: string | undefined }) {
	return <p className={cn("mt-[18px] mb-0 max-w-[620px] text-[17px] text-fg2", className)}>{children}</p>;
}

const MORE_LINK_CLASS =
	"inline-flex items-center gap-1.5 text-[14px] text-brand [&>svg]:transition-transform [&>svg]:duration-150 hover:[&>svg]:translate-x-[3px]";

export function MoreLink({ href, children }: { href: string; children: string }) {
	return (
		<a href={href} target="_blank" rel="noopener" className={MORE_LINK_CLASS}>
			{children}
			<ArrowRight aria-hidden="true" className="size-[15px]" />
		</a>
	);
}
