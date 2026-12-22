import { createContext, use, useId, useState } from "react";
import { LayoutGroup, MotionConfig, motion as motionElement } from "motion/react";

import {
	Sidebar as SidebarBase,
	SidebarContent as SidebarContentBase,
	SidebarFooter,
	SidebarGroup,
	SidebarGroupLabel as SidebarGroupLabelBase,
	SidebarHeader,
	SidebarInset as SidebarInsetBase,
	SidebarMenu,
	SidebarMenuButton as SidebarMenuButtonBase,
	SidebarMenuItem,
	SidebarProvider as SidebarProviderBase,
	useSidebar,
} from "@/components/ui/sidebar";
import { layoutNumber, useLayout } from "@/lib/layout";
import { cn } from "@/lib/utils";

const motion = "duration-[220ms] ease-[cubic-bezier(0.2,0.7,0.2,1)]";

const WIDTH_MIN = 200;
const WIDTH_MAX = 360;
const WIDTH_DEFAULT = 232;
const KEY_STEP = 8;
const parseWidth = layoutNumber(WIDTH_DEFAULT, WIDTH_MIN, WIDTH_MAX);

interface SidebarWidth {
	width: number;
	setWidth: (width: number, persist?: boolean) => void;
	setResizing: (resizing: boolean) => void;
}

const SidebarWidthContext = createContext<SidebarWidth | null>(null);

function SidebarProvider({ style, className, ...props }: React.ComponentProps<typeof SidebarProviderBase>) {
	const [saved, save] = useLayout("sidebar", parseWidth);
	const [dragged, setDragged] = useState<number | null>(null);
	const [resizing, setResizing] = useState(false);
	const width = dragged ?? saved;
	// A drag passes persist=false for each move and saves once when it ends.
	const resize = (next: number, persist = true) => {
		const clamped = Math.min(WIDTH_MAX, Math.max(WIDTH_MIN, Math.round(next)));
		setDragged(persist ? null : clamped);
		if (persist) save(clamped === WIDTH_DEFAULT ? null : clamped);
	};
	return (
		<SidebarWidthContext value={{ width, setWidth: resize, setResizing }}>
			<SidebarProviderBase
				style={{ "--sidebar-width": `${width}px`, ...style } as React.CSSProperties}
				data-resizing={resizing}
				className={cn(
					"[&_[data-slot=sidebar-gap]]:duration-[220ms] [&_[data-slot=sidebar-gap]]:ease-[cubic-bezier(0.2,0.7,0.2,1)]",
					"data-[resizing=true]:[&_[data-slot=sidebar-container]]:transition-none data-[resizing=true]:[&_[data-slot=sidebar-gap]]:transition-none",
					className,
				)}
				{...props}
			/>
		</SidebarWidthContext>
	);
}

/** A drag handle on the sidebar's right edge; the pointer is captured so the drag survives leaving the 7px strip. */
function SidebarResizer() {
	const ctx = use(SidebarWidthContext);
	const { isMobile } = useSidebar();
	const [drag, setDrag] = useState<{ startX: number; startWidth: number } | null>(null);
	// The sidebar of a phone is a drawer with its own fixed width.
	if (ctx === null || isMobile) return null;
	const { width, setWidth, setResizing } = ctx;
	const end = () => {
		if (drag !== null) setWidth(width);
		setDrag(null);
		setResizing(false);
	};
	return (
		<div
			role="separator"
			aria-orientation="vertical"
			aria-label="Resize sidebar"
			aria-valuenow={width}
			aria-valuemin={WIDTH_MIN}
			aria-valuemax={WIDTH_MAX}
			tabIndex={0}
			data-dragging={drag !== null}
			className="absolute inset-y-0 right-0 z-10 w-[7px] cursor-col-resize touch-none outline-none after:absolute after:inset-y-0 after:right-0 after:w-0.5 after:bg-transparent after:transition-colors after:duration-[140ms] hover:after:bg-foreground/20 focus-visible:after:bg-foreground/20 data-[dragging=true]:after:bg-foreground/20"
			onPointerDown={(e) => {
				e.currentTarget.setPointerCapture(e.pointerId);
				setDrag({ startX: e.clientX, startWidth: width });
				setResizing(true);
			}}
			onPointerMove={(e) => {
				if (drag !== null) setWidth(drag.startWidth + e.clientX - drag.startX, false);
			}}
			onPointerUp={end}
			onPointerCancel={end}
			onDoubleClick={() => {
				setWidth(WIDTH_DEFAULT);
			}}
			onKeyDown={(e) => {
				const next =
					e.key === "ArrowLeft"
						? width - KEY_STEP
						: e.key === "ArrowRight"
							? width + KEY_STEP
							: e.key === "Home"
								? WIDTH_MIN
								: e.key === "End"
									? WIDTH_MAX
									: null;
				if (next === null) return;
				e.preventDefault();
				setWidth(next);
			}}
		/>
	);
}

function Sidebar({ className, children, ...props }: React.ComponentProps<typeof SidebarBase>) {
	const { open, isMobile } = useSidebar();
	return (
		<SidebarBase
			inert={!isMobile && !open}
			variant="inset"
			collapsible="offcanvas"
			className={cn(motion, "z-30 p-0", className)}
			{...props}
		>
			{children}
			<SidebarResizer />
		</SidebarBase>
	);
}

function SidebarInset({ className, ...props }: React.ComponentProps<typeof SidebarInsetBase>) {
	return (
		<SidebarInsetBase
			className={cn(
				"min-w-0 bg-background transition-[margin] md:peer-data-[variant=inset]:rounded-[12px] md:peer-data-[variant=inset]:border md:peer-data-[variant=inset]:border-line md:peer-data-[variant=inset]:shadow-[0_1px_2px_rgba(0,0,0,0.04)]",
				motion,
				className,
			)}
			{...props}
		/>
	);
}

function SidebarGroupLabel({ className, ...props }: React.ComponentProps<typeof SidebarGroupLabelBase>) {
	return (
		<SidebarGroupLabelBase
			className={cn("h-auto rounded-sm px-2.5 pt-[18px] pb-1.5 text-[12px] font-normal text-fg3", className)}
			{...props}
		/>
	);
}

function SidebarMenuButton({ className, ...props }: React.ComponentProps<typeof SidebarMenuButtonBase>) {
	return (
		<SidebarMenuButtonBase
			className={cn(
				"relative isolate h-8 gap-2.5 rounded-[5px] px-2.5 text-[13.5px] text-fg2 transition-colors duration-150 ease-out hover:bg-shell-hover hover:text-fg2 active:bg-shell-hover active:text-fg2 data-active:bg-transparent data-active:font-medium data-active:text-foreground data-active:hover:bg-transparent data-active:hover:text-foreground [&_svg]:size-4 [&_svg]:text-fg3 data-active:[&_svg]:text-foreground",
				className,
			)}
			{...props}
		/>
	);
}

function SidebarContent({ className, children, ...props }: React.ComponentProps<typeof SidebarContentBase>) {
	const id = useId();
	return (
		<MotionConfig reducedMotion="user">
			<LayoutGroup id={id}>
				<SidebarContentBase className={cn("isolate", className)} {...props}>
					{/* The highlight slides relative to the list, whatever the page scroll does. */}
					<motionElement.div layout layoutRoot className="flex flex-col">
						{children}
					</motionElement.div>
				</SidebarContentBase>
			</LayoutGroup>
		</MotionConfig>
	);
}

function SidebarHighlight() {
	return (
		<motionElement.span
			aria-hidden
			data-slot="sidebar-highlight"
			layoutId="sidebar-highlight"
			initial={false}
			transition={{ layout: { duration: 0.22, ease: [0.2, 0.8, 0.2, 1] } }}
			className="pointer-events-none absolute inset-0 -z-10 rounded-[5px] bg-shell-active"
		/>
	);
}

export {
	SidebarHighlight,
	Sidebar,
	SidebarContent,
	SidebarFooter,
	SidebarGroup,
	SidebarGroupLabel,
	SidebarHeader,
	SidebarInset,
	SidebarMenu,
	SidebarMenuButton,
	SidebarMenuItem,
	SidebarProvider,
	useSidebar,
};
