import { createContext, useId, type ComponentProps, type ReactNode } from "react";

import { Field as FieldBase, FieldDescription, FieldError as FieldErrorBase, FieldLabel } from "@/components/ui/field";
import { cn } from "@/lib/utils";

export const FieldControlContext = createContext<
	{ id: string; labelId: string; describedBy: string | undefined; invalid: boolean } | undefined
>(undefined);

export function Field({
	label,
	aside,
	hint,
	error,
	reserve = false,
	className,
	children,
}: {
	label: ReactNode;
	aside?: ReactNode;
	hint?: ReactNode;
	error?: ReactNode;
	/** Keeps the line below the control so an error appearing does not move what follows. */
	reserve?: boolean;
	className?: string;
	children: ReactNode;
}) {
	const id = useId();
	const labelId = useId();
	const messageId = useId();
	const failed = error !== undefined && error !== null && error !== false;
	const message = failed ? error : hint;
	const heading = (
		<FieldLabel id={labelId} htmlFor={id} className="text-[13px] font-medium text-foreground">
			{label}
		</FieldLabel>
	);
	return (
		<FieldBase className={cn("min-w-0 gap-1.5", className)}>
			{aside === undefined ? (
				heading
			) : (
				<span className="flex items-baseline justify-between gap-2.5">
					{heading}
					{aside}
				</span>
			)}
			<FieldControlContext
				value={{ id, labelId, describedBy: message == null ? undefined : messageId, invalid: failed }}
			>
				{children}
			</FieldControlContext>
			{failed ? (
				<FieldError
					id={messageId}
					role={undefined}
					className={cn("text-[12.5px] text-bad-fg", reserve && "min-h-[19px]")}
				>
					{error}
				</FieldError>
			) : hint != null ? (
				<FieldDescription id={messageId} className="m-0 text-[12.5px] text-fg3">
					{hint}
				</FieldDescription>
			) : (
				reserve && <span aria-hidden className="block min-h-[19px]" />
			)}
		</FieldBase>
	);
}

export function FieldError({ className, ...props }: ComponentProps<typeof FieldErrorBase>) {
	return <FieldErrorBase className={cn("text-[12.5px] text-bad-fg", className)} {...props} />;
}
