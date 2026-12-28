import type { ReactNode } from "react";

/** Consecutive draft sections that lock together. */
export const SECTION_GROUP_CLASS =
	"flex flex-col py-0! [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0";

export function DrawerSection({
	title,
	actions,
	children,
}: {
	title: ReactNode;
	actions?: ReactNode;
	children?: ReactNode;
}) {
	return (
		<section className="flex flex-col gap-3">
			<div className="flex min-h-[30px] flex-wrap items-center justify-between gap-x-3 gap-y-2">
				<h3 className="m-0 text-[14px] font-medium tracking-[-0.01em]">{title}</h3>
				{actions}
			</div>
			{children}
		</section>
	);
}

export function FooterError({ message }: { message: ReactNode }) {
	if (message === null) return null;
	return (
		<span role="alert" className="text-bad-fg">
			{message}
		</span>
	);
}
