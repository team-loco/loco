import type { ReactNode } from "react";

import type { ButtonVariant } from "./Button";

import {
	AlertDialog,
	AlertDialogAction,
	AlertDialogCancel,
	AlertDialogContent,
	AlertDialogDescription,
	AlertDialogFooter,
	AlertDialogHeader,
	AlertDialogTitle,
} from "./AlertDialog";

export function ConfirmDialog({
	open,
	title,
	description,
	children,
	confirmLabel,
	pendingLabel,
	pending = false,
	confirmDisabled = false,
	cancelLabel = "Cancel",
	confirmVariant,
	onConfirm,
	onClose,
}: {
	open: boolean;
	title: ReactNode;
	description: ReactNode;
	children?: ReactNode;
	confirmLabel: string;
	pendingLabel?: string;
	pending?: boolean;
	confirmDisabled?: boolean;
	cancelLabel?: string;
	confirmVariant?: ButtonVariant;
	onConfirm: () => void;
	onClose: () => void;
}) {
	return (
		<AlertDialog
			open={open}
			onOpenChange={(next) => {
				if (!next && !pending) onClose();
			}}
		>
			<AlertDialogContent>
				<AlertDialogHeader>
					<AlertDialogTitle>{title}</AlertDialogTitle>
					<AlertDialogDescription>{description}</AlertDialogDescription>
					{children}
				</AlertDialogHeader>
				<AlertDialogFooter>
					<AlertDialogCancel disabled={pending}>{cancelLabel}</AlertDialogCancel>
					<AlertDialogAction variant={confirmVariant} disabled={pending || confirmDisabled} onClick={onConfirm}>
						{pending ? (pendingLabel ?? confirmLabel) : confirmLabel}
					</AlertDialogAction>
				</AlertDialogFooter>
			</AlertDialogContent>
		</AlertDialog>
	);
}
