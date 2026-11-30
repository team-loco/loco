import { useQuery } from "@connectrpc/connect-query";
import {
	BookOpenIcon,
	KeyboardIcon,
	Building2Icon,
	ChevronsUpDownIcon,
	KeyRoundIcon,
	LifeBuoyIcon,
	LinkIcon,
	LogOutIcon,
	ArrowUpRightIcon,
	UserIcon,
} from "lucide-react";
import { Suspense, useEffect, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";

import { useAuth } from "@/auth/AuthProvider";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/design/Avatar";
import { LocoLogo } from "@/components/design/LocoLogo";
import { Switch } from "@/components/design/Switch";
import { ThemeSwatch } from "@/components/design/ThemePreview";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuGroup,
	DropdownMenuItem,
	DropdownMenuRadioGroup,
	DropdownMenuRadioItem,
	DropdownMenuSeparator,
	DropdownMenuSub,
	DropdownMenuSubContent,
	DropdownMenuSubTrigger,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import {
	Sidebar,
	SidebarHighlight,
	SidebarContent,
	SidebarFooter,
	SidebarGroup,
	SidebarGroupLabel,
	SidebarHeader,
	SidebarMenu,
	SidebarMenuButton,
	SidebarMenuItem,
	useSidebar,
} from "@/components/design/Sidebar";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useInSystem } from "@/hooks/useInSystem";
import { SYSTEM_PATH, SYSTEM_RETURN_KEY, systemAccess } from "@/lib/system";
import { expandOrgLink } from "@/lib/org-links";
import { colorThemes, parseColorTheme } from "@/lib/theme";
import { useStoredValue } from "@/lib/storage";
import { userLabel } from "@/lib/user";
import { cn } from "@/lib/utils";
import { useTheme } from "@/lib/use-theme";
import { accountSettingsPath, workspacePath } from "@/lib/routes";

import { useNavSections } from "./nav";
import { SidebarToggle } from "./SidebarToggle";
import { ModePicker } from "./ModePicker";
import { useOpenShortcuts } from "./KeyboardShortcuts";

interface NavItem {
	name: string;
	icon: ReactNode;
	to?: string | undefined;
	href?: string;
	active: boolean;
}

const NAME_SEPARATORS = /[\s._-]+/;

function initials(name: string): string {
	const parts = name.trim().split(NAME_SEPARATORS).filter(Boolean);
	const first = parts[0]?.[0] ?? "?";
	const second = parts[1]?.[0] ?? "";
	return (first + second).toUpperCase();
}

export function AppSidebar() {
	const navigate = useNavigate();
	const { user, logout } = useAuth();
	const { theme, color, setColor } = useTheme();
	const openShortcuts = useOpenShortcuts();
	const { setOpenMobile } = useSidebar();
	const { pathname, search } = useLocation();
	// Active-icon motion plays for navigation, not for the page the app loaded on.
	const [seenPath, setSeenPath] = useState(pathname);
	const [navigated, setNavigated] = useState(false);
	if (seenPath !== pathname) {
		setSeenPath(pathname);
		setNavigated(true);
	}
	// The mobile sheet closes on every navigation, however it started.
	useEffect(() => {
		setOpenMobile(false);
	}, [pathname, setOpenMobile]);
	const dark = theme === "dark";
	const colorName = colorThemes.find((t) => t.id === color)?.name ?? "";
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { data: config } = useQuery(getConfig, {});
	const hasSystemRole = systemAccess(useMyScopes().scopes) !== "none";
	const system = useInSystem();
	const [systemReturn, setSystemReturn] = useStoredValue(SYSTEM_RETURN_KEY, "");
	const [accountMenuOpen, setAccountMenuOpen] = useState(false);
	const [systemTarget, setSystemTarget] = useState<boolean | null>(null);

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const wsBase = hasWs ? workspacePath(activeOrgId, activeWorkspaceId) : null;

	const orgLinks: NavItem[] =
		activeOrgId !== null
			? (config?.orgLinks ?? []).map((link) => ({
					name: link.label,
					icon: <LinkIcon />,
					href: expandOrgLink(link.url, activeOrgId),
					active: false,
				}))
			: [];

	const sections: { label?: string | undefined; items: NavItem[] }[] = useNavSections().map((section) => ({
		label: section.label,
		items: section.label === "Organization" ? [...section.pages, ...orgLinks] : section.pages,
	}));

	const displayName = user === null ? "" : userLabel(user);

	return (
		<Sidebar>
			<SidebarHeader className="relative mt-[9px] h-14 shrink-0 flex-row items-center justify-center px-12 py-0">
				<Link
					to={wsBase ?? "/dashboard"}
					aria-label="Loco dashboard"
					className="flex h-8 items-center rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-sidebar-ring"
				>
					<LocoLogo className="w-[46px]" />
				</Link>
				<SidebarToggle className="absolute top-3 right-2.5" />
			</SidebarHeader>

			<SidebarContent className="gap-0 px-3 pt-3 pb-3" data-navigated={navigated ? "" : undefined}>
				{sections.map((section) => (
					<SidebarGroup key={section.label ?? "root"} className="p-0">
						{section.label !== undefined && <SidebarGroupLabel>{section.label}</SidebarGroupLabel>}
						<SidebarMenu className="gap-0.5">
							{section.items.map((item) => (
								<SidebarMenuItem key={item.href === undefined ? item.name : `${item.name} ${item.href}`}>
									{item.active && item.to !== undefined && <SidebarHighlight />}
									{item.href !== undefined ? (
										<SidebarMenuButton render={<a href={item.href} target="_blank" rel="noopener noreferrer" />}>
											{item.icon}
											<span className="flex-1 truncate">{item.name}</span>
											<ArrowUpRightIcon className="text-fg3" />
										</SidebarMenuButton>
									) : item.to !== undefined ? (
										<SidebarMenuButton
											isActive={item.active}
											data-nav={item.name}
											aria-current={item.active ? "page" : undefined}
											render={<Link to={item.to} />}
										>
											{item.icon}
											<span>{item.name}</span>
										</SidebarMenuButton>
									) : (
										<SidebarMenuButton
											aria-disabled
											className="text-fg4 aria-disabled:pointer-events-auto aria-disabled:cursor-not-allowed aria-disabled:opacity-100 hover:bg-transparent hover:text-fg4 [&_svg]:text-fg4"
										>
											{item.icon}
											<span className="flex-1">{item.name}</span>
										</SidebarMenuButton>
									)}
								</SidebarMenuItem>
							))}
						</SidebarMenu>
					</SidebarGroup>
				))}
			</SidebarContent>

			<SidebarFooter className="p-3">
				<DropdownMenu
					open={accountMenuOpen}
					onOpenChange={(open) => {
						setAccountMenuOpen(open);
						if (open) setSystemTarget(null);
					}}
				>
					<DropdownMenuTrigger
						data-slot="account-button"
						className="relative flex h-9 w-full items-center justify-center rounded-md px-[30px] outline-none transition-colors duration-150 hover:bg-shell-hover focus-visible:ring-2 focus-visible:ring-sidebar-ring aria-expanded:bg-shell-hover"
					>
						<UserAvatar
							name={displayName}
							src={user?.avatarUrl}
							className="absolute top-1/2 left-[7px] size-[22px] -translate-y-1/2 text-[9.5px]"
						/>
						<span className="min-w-0 truncate text-[13.5px] font-medium">{displayName}</span>
						<ChevronsUpDownIcon className="absolute top-1/2 right-2 size-4 -translate-y-1/2 text-fg3" />
					</DropdownMenuTrigger>
					<DropdownMenuContent
						className="w-[264px] overflow-hidden p-0"
						side="top"
						align="start"
						positionMethod="fixed"
					>
						<div className="flex items-center gap-3 px-4 py-3.5">
							<UserAvatar name={displayName} src={user?.avatarUrl} className="size-10 text-[13px]" />
							<span className="flex min-w-0 flex-col">
								<span className="truncate text-[15px] font-semibold">{displayName}</span>
								<span className="truncate text-[13px] text-fg3">{user?.email ?? ""}</span>
							</span>
						</div>
						<MenuSeparator />
						<MenuGroup>
							<MenuLink
								icon={<UserIcon />}
								onClick={() => {
									void navigate(accountSettingsPath(activeOrgId, activeWorkspaceId));
								}}
							>
								Account
							</MenuLink>
							<MenuLink
								icon={<KeyRoundIcon />}
								onClick={() => {
									void navigate("/tokens?owner=user");
								}}
							>
								Personal access tokens
							</MenuLink>
						</MenuGroup>
						<MenuSeparator />
						<MenuGroup>
							<MenuLink
								icon={<Building2Icon />}
								onClick={() => {
									void navigate("/organizations");
								}}
							>
								Organizations
							</MenuLink>
						</MenuGroup>
						{hasSystemRole && (
							<>
								<MenuSeparator />
								<MenuGroup>
									<DropdownMenuItem
										role="menuitemcheckbox"
										aria-checked={systemTarget ?? system}
										className={menuItem}
										closeOnClick={false}
										disabled={systemTarget !== null}
										onClick={() => {
											setSystemTarget(!system);
										}}
										ref={(item) => {
											if (item === null || systemTarget === null) return;
											if (!accountMenuOpen) return;
											let cancelled = false;
											const animations = item.getAnimations({ subtree: true });
											async function finishSwitch() {
												await Promise.allSettled(animations.map(async (animation) => await animation.finished));
												if (cancelled) return;
												setAccountMenuOpen(false);
												if (systemTarget) {
													setSystemReturn(pathname + search);
													void navigate(SYSTEM_PATH);
												} else {
													void navigate(systemReturn === "" ? "/dashboard" : systemReturn);
													setSystemReturn("");
												}
											}
											void finishSwitch();
											return () => {
												cancelled = true;
											};
										}}
									>
										System
										<Switch
											checked={systemTarget ?? system}
											tabIndex={-1}
											aria-hidden
											className="pointer-events-none motion-reduce:transition-none [&_[data-slot=switch-thumb]]:motion-reduce:transition-none"
										/>
									</DropdownMenuItem>
								</MenuGroup>
							</>
						)}
						<MenuSeparator />
						<MenuGroup>
							<MenuLink icon={<KeyboardIcon />} onClick={openShortcuts}>
								Keyboard shortcuts
							</MenuLink>
							<ExternalMenuLink icon={<BookOpenIcon />} href="https://github.com/team-loco/loco">
								Documentation
							</ExternalMenuLink>
							<ExternalMenuLink icon={<LifeBuoyIcon />} href="https://github.com/team-loco/loco/issues">
								Support
							</ExternalMenuLink>
						</MenuGroup>
						<MenuSeparator />
						<MenuGroup>
							<ModePicker />
							<DropdownMenuSub>
								<DropdownMenuSubTrigger className={cn(menuItem, "gap-2 [&>svg:last-child]:ml-0")}>
									<span className="flex-1">Color theme</span>
									<span className="flex items-center gap-2 text-[13px] text-fg3">
										<ThemeSwatch color={color} dark={dark} />
										{colorName}
									</span>
								</DropdownMenuSubTrigger>
								<DropdownMenuSubContent className="w-[224px]">
									<DropdownMenuRadioGroup
										value={color}
										onValueChange={(value: string) => {
											setColor(parseColorTheme(value));
										}}
									>
										{colorThemes.map((t) => (
											<DropdownMenuRadioItem key={t.id} value={t.id} className="min-h-9">
												<Suspense fallback={<span aria-hidden className="size-4 shrink-0" />}>
													<ThemeSwatch color={t.id} dark={dark} />
												</Suspense>
												{t.name}
											</DropdownMenuRadioItem>
										))}
									</DropdownMenuRadioGroup>
								</DropdownMenuSubContent>
							</DropdownMenuSub>
						</MenuGroup>
						<MenuSeparator />
						<MenuGroup>
							<MenuLink
								icon={<LogOutIcon />}
								destructive
								onClick={() => {
									void logout();
								}}
							>
								Sign out
							</MenuLink>
						</MenuGroup>
					</DropdownMenuContent>
				</DropdownMenu>
			</SidebarFooter>
		</Sidebar>
	);
}

function MenuGroup({ children }: { children: ReactNode }) {
	return <DropdownMenuGroup className="py-1">{children}</DropdownMenuGroup>;
}

function MenuSeparator() {
	return <DropdownMenuSeparator className="mx-0 my-0" />;
}

const menuItem = "h-10 justify-between rounded-none px-4 text-[14px]";

function MenuLink({
	icon,
	children,
	onClick,
	destructive,
	closeOnClick,
}: {
	icon: ReactNode;
	children: ReactNode;
	onClick: () => void;
	destructive?: boolean;
	closeOnClick?: boolean;
}) {
	return (
		<DropdownMenuItem
			onClick={onClick}
			closeOnClick={closeOnClick}
			variant={destructive === true ? "destructive" : "default"}
			className={menuItem}
		>
			{children}
			<span className="flex text-fg3 [&_svg]:size-[17px]">{icon}</span>
		</DropdownMenuItem>
	);
}

function ExternalMenuLink({ icon, href, children }: { icon: ReactNode; href: string; children: ReactNode }) {
	return (
		<DropdownMenuItem render={<a href={href} target="_blank" rel="noopener noreferrer" />} className={menuItem}>
			<span className="flex items-center gap-2">
				{children}
				<ArrowUpRightIcon className="size-3.5 text-fg3" />
			</span>
			<span className="flex text-fg3 [&_svg]:size-[17px]">{icon}</span>
		</DropdownMenuItem>
	);
}

function UserAvatar({ name, src, className }: { name: string; src?: string | undefined; className?: string }) {
	return (
		<Avatar className={className}>
			{src !== undefined && src !== "" && <AvatarImage src={src} alt="" />}
			<AvatarFallback>{initials(name)}</AvatarFallback>
		</Avatar>
	);
}
