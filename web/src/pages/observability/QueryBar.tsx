import { useSearchShortcut } from "@/hooks/useSearchShortcut";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { HistoryIcon, SearchIcon, StarIcon, XIcon } from "lucide-react";
import { toast } from "@/lib/toast";

import {
	Combobox,
	ComboboxChipsInput,
	ComboboxContent,
	ComboboxEmpty,
	ComboboxGroup,
	ComboboxItem,
	ComboboxLabel,
	ComboboxList,
	useComboboxAnchor,
} from "@/components/design/Combobox";
import { Button } from "@/components/design/Button";
import { Kbd } from "@/components/design/Kbd";
import { formatCount } from "@/lib/format";
import { formatRelative } from "@/lib/time";
import { attributeGroup } from "@/lib/attribute-groups";
import { usePinnedQueries } from "@/lib/preferences";
import { useStoredJSON } from "@/lib/useStorage";
import { cn } from "@/lib/utils";

import { type ObsResource, useObs } from "./context";
import { levelStyle } from "./format";
import {
	COMPLETED_TOKEN_RE,
	type FieldDef,
	type FieldKey,
	type QueryError,
	type Token,
	addRecent,
	fieldDef,
	hasBoolean,
	insideOpenQuote,
	parseQuery,
	queryKeyKind,
	queryLevel,
	queryStr,
	quoteValue,
	recentKey,
	recentQueries,
	recentQuery,
	sameToken,
	shownRecent,
	tokenSupport,
	fieldValue,
	searchesText,
	viewFields,
	withAnotherChoice,
} from "./query";
import type { ObservabilityView } from "@/lib/routes";
import { Dot } from "./shared";

interface Suggestion {
	key: string;
	icon?: ReactNode;
	main: string;
	hint: string;
	apply: () => void;
	remove?: { label: string; run: () => void };
}

interface Group {
	title: string;
	items: Suggestion[];
	clear?: { label: string; run: () => void };
}

// A value that closes a group is complete, so it gets no suggestions.
const VALUE_WORD_RE = /^(-?)(\w+):([^()]*)$/;
const MAX_VALUES = 10;
const MAX_TEXT_VALUES = 3;
const MAX_ATTRIBUTES = 10;
const NO_ATTRIBUTES: readonly string[] = [];
const TEXT_VALUE_KEYS = new Set<FieldKey>(["resource", "component", "cluster", "level", "region"]);
const RECENT_SAVE_MS = 1500;

export type ValueCounts = (key: FieldKey) => [value: string, count: number, label?: string][];

function placeholder(view: ObservabilityView, installation: boolean): string {
	if (installation) {
		return view === "logs"
			? "Search messages by whole word, or filter as in component:loco-api or @user.id:42…"
			: "Filter as in component:loco-api or cluster:…";
	}
	switch (view) {
		case "logs":
			return "Search messages by whole word, or filter as in level:error or @user.id:42…";
		case "metrics":
		case "traces":
		case "events":
			return "Filter as in resource:web";
	}
}

function searchLabel(view: ObservabilityView, text: string): string {
	switch (view) {
		case "traces":
			return `Search root span names for “${text}”`;
		case "events":
			return `Search events for “${text}”`;
		case "logs":
		case "metrics":
			return `Search messages for “${text}”`;
	}
}

/** The text a person continues typing after: a group ends with a space, so the next word starts a term. */
function editable(text: string): string {
	return text.endsWith(")") ? `${text} ` : text;
}

function useOpenState(onChange: ((open: boolean) => void) | undefined) {
	const [open, setOpen] = useState(false);
	const change = (next: boolean) => {
		setOpen(next);
		onChange?.(next);
	};
	return [open, change] as const;
}

interface QueryBarProps {
	valueCounts: ValueCounts;
	/** Fields whose counts come from the loaded lines, not the whole range. */
	sampledKeys?: ReadonlySet<FieldKey>;
	/** Attribute keys the view's data holds, suggested after the built-in fields. */
	attributes?: readonly string[];
	/** Called whenever the suggestion list opens or closes. */
	onOpenChange?: (open: boolean) => void;
}

/** The query a bar edits and where its pinned and recent searches are kept. */
export interface QueryState {
	orgId: string;
	workspaceId: string;
	view: ObservabilityView;
	/** Reads Loco's own telemetry: fields name components and clusters, not resources. */
	installation?: boolean;
	tokens: Token[];
	text: string;
	setQuery: (tokens: Token[], text: string) => void;
	resourceByName: ReadonlyMap<string, ObsResource>;
}

/** The query bar of an observability view, editing the view's query. */
export function QueryBar(props: QueryBarProps) {
	const { orgId, workspaceId, installation, view, tokens, text, setQuery, resourceByName } = useObs();
	return (
		<QueryInput {...props} state={{ orgId, workspaceId, installation, view, tokens, text, setQuery, resourceByName }} />
	);
}

export function QueryInput({
	state,
	valueCounts,
	sampledKeys,
	attributes = NO_ATTRIBUTES,
	onOpenChange,
}: QueryBarProps & { state: QueryState }) {
	const { orgId, workspaceId, installation = false, view, tokens, text: applied, setQuery, resourceByName } = state;
	const [text, setText] = useState(() => editable(applied));
	const [synced, setSynced] = useState(applied);
	if (synced !== applied) {
		setSynced(applied);
		setText(editable(applied));
	}
	const [open, setOpen] = useOpenState(onOpenChange);
	const [now, setNow] = useState(Date.now);
	const highlightedRef = useRef<Suggestion | undefined>(undefined);
	const anchor = useComboboxAnchor();
	const [pinnedList, savePin] = usePinnedQueries(workspaceId, view);
	const scope = recentKey(orgId, workspaceId, view);
	const [recent, updateRecent] = useStoredJSON(scope, recentQueries);
	const searchShortcut = view === "logs" || view === "traces";
	const inputRef = useSearchShortcut(searchShortcut);

	const appliedRecent = recentQuery(view, tokens, applied);
	useEffect(() => {
		if (appliedRecent === "") return;
		const timer = setTimeout(() => {
			updateRecent((list) => addRecent(list, appliedRecent, Date.now()));
		}, RECENT_SAVE_MS);
		return () => {
			clearTimeout(timer);
		};
	}, [appliedRecent, updateRecent]);

	const fields = viewFields(view, installation);
	const attributeView = view === "logs" || view === "traces" ? view : null;
	const support = tokenSupport(view, tokens);
	const words = text.split(" ");
	const cur = words.at(-1) ?? "";
	const focusInput = () => {
		inputRef.current?.focus();
	};

	const setTokens = (next: Token[], nextText = text) => {
		setText(nextText);
		setQuery(next, applied);
	};

	const addToken = (t: Token) => {
		const rest = text.split(" ");
		rest.pop();
		// Events matches either of two terms of one field; the other views need a group.
		const either =
			t.neg || view === "events" ? null : withAnotherChoice(queryStr(tokens, rest.join(" ")), t.key, t.value);
		if (either !== null) {
			const next = parseQuery(either);
			setText(editable(next.text));
			setQuery(next.tokens, next.text);
			setOpen(true);
			focusInput();
			return;
		}
		// A term of a query with OR or parentheses stays in the text, where its place decides what it means.
		if (hasBoolean(text)) {
			setText(`${[...rest, queryStr([t], "")].join(" ")} `);
			focusInput();
			return;
		}
		const exists = tokens.some((x) => sameToken(x, t));
		setTokens(exists ? tokens : [...tokens, t], rest.join(" ") + (rest.length > 0 ? " " : ""));
		setOpen(true);
		focusInput();
	};

	const commit = () => {
		const p = parseQuery(text);
		const nextTokens = [...tokens, ...p.tokens];
		setText(p.text);
		setQuery(nextTokens, p.text);
		setOpen(false);
	};

	const loadQuery = (q: string) => {
		const p = parseQuery(q);
		setText(p.text);
		setQuery(p.tokens, p.text);
		setOpen(false);
	};

	const keyItem = (key: string, hint: string, neg: boolean): Suggestion => ({
		key: `f:${key}:${String(neg)}`,
		main: `${neg ? "-" : ""}${key}`,
		hint,
		apply: () => {
			const w = text.split(" ");
			w.pop();
			setText([...w, `${neg ? "-" : ""}${key}:`].join(" "));
			setOpen(true);
			focusInput();
		},
	});
	const fieldItems = (list: FieldDef[], neg: boolean) => list.map((f) => keyItem(f.key, f.label, neg));
	// Attribute keys the data holds that a query can filter by and no field names, matching word anywhere in the key.
	const attributeItems = (neg: boolean, word = "") =>
		attributeView === null
			? []
			: [...new Set(attributes)]
					.filter(
						(k) =>
							fieldDef(k) === undefined &&
							queryKeyKind(k, attributeView) === "attribute" &&
							k.toLowerCase().includes(word),
					)
					.toSorted()
					.slice(0, MAX_ATTRIBUTES)
					.map((k) => keyItem(k, attributeGroup(k), neg));

	// value is the token as written; v is the value it matches, which the list shows.
	const valueItem = (
		key: FieldKey,
		v: string,
		c: number,
		neg: boolean,
		value = quoteValue(v),
		label?: string,
	): Suggestion => {
		const res = resourceByName.get(v);
		const icon =
			key === "level" ? (
				<span className={cn("size-2 rounded-full", levelStyle(queryLevel(v)).dot)} />
			) : key === "resource" && res !== undefined ? (
				<Dot size={8} color={res.color} />
			) : undefined;
		const namedCluster = key === "cluster" && label !== undefined;
		let hint = label ?? "";
		if (label === undefined && c > 0) hint = formatCount(c);
		if (namedCluster) hint = v;
		return {
			key: `v:${key}:${v}`,
			icon,
			main: `${neg ? "-" : ""}${key}:${namedCluster ? quoteValue(label) : value}`,
			hint,
			apply: () => {
				addToken({ neg, key, value });
			},
		};
	};

	const visibleRecent =
		cur.trim() === "" && scope !== null ? shownRecent(recent, recentQuery(view, tokens, text), pinnedList) : [];
	const groups: Group[] = [];
	const vm = VALUE_WORD_RE.exec(cur);
	const vmDef = fieldDef(vm?.[2] ?? "");
	if (vm && vmDef !== undefined) {
		const neg = vm[1] === "-";
		const part = vm[3] ?? "";
		const pref = part.toLowerCase();
		const vals = vmDef.views.includes(view)
			? valueCounts(vmDef.key)
					.filter(([v, , label]) => v.toLowerCase().includes(pref) || label?.toLowerCase().includes(pref))
					.slice(0, MAX_VALUES)
			: [];
		const knownValue = vals.some(([v, , label]) => v.toLowerCase() === pref || label?.toLowerCase().includes(pref));
		const typed: [string, number, string, string | undefined][] =
			part !== "" && !knownValue ? [[part, 0, part, undefined]] : [];
		const entries = [
			...typed,
			...vals.map(([v, c, label]): [string, number, string, string | undefined] => [
				v,
				c,
				fieldValue(vmDef.key, v),
				label,
			]),
		];
		const items = entries.map(([v, c, written, label]) => valueItem(vmDef.key, v, c, neg, written, label));
		groups.push({
			title: `${vmDef.key} values${sampledKeys?.has(vmDef.key) ? ", counts from loaded lines" : ""}`,
			items,
		});
	} else if (cur === "-") {
		groups.push({ title: "Attributes", items: [...fieldItems(fields, true), ...attributeItems(true)] });
	} else if (cur.trim() === "") {
		if (pinnedList.length > 0) {
			groups.push({
				title: "Pinned",
				items: pinnedList.map((q) => ({
					key: `p:${q}`,
					icon: <StarIcon className="size-3.5 text-warn" />,
					main: q,
					hint: "",
					apply: () => {
						loadQuery(q);
					},
					remove: {
						label: `Unpin ${q}`,
						run: () => {
							savePin({ query: q, pinned: false });
						},
					},
				})),
			});
		}
		if (visibleRecent.length > 0) {
			groups.push({
				title: "Recent",
				clear: {
					label: "Clear recent searches",
					run: () => {
						updateRecent(() => null);
					},
				},
				items: visibleRecent.map((r) => ({
					key: `r:${r.q}`,
					icon: <HistoryIcon className="size-3.5" />,
					main: r.q,
					hint: formatRelative(r.ts, now, { past: true }),
					apply: () => {
						loadQuery(r.q);
					},
					remove: {
						label: `Remove ${r.q}`,
						run: () => {
							updateRecent((list) => list.filter((x) => x.q !== r.q));
						},
					},
				})),
			});
		}
		groups.push({ title: "Filter by an attribute", items: [...fieldItems(fields, false), ...attributeItems(false)] });
	} else {
		if (searchesText(view)) {
			groups.push({
				title: "Search",
				items: [
					{
						key: "search",
						icon: <SearchIcon className="size-3.5" />,
						main: searchLabel(view, text.trim()),
						hint: "enter",
						apply: commit,
					},
				],
			});
		}
		const neg = cur.startsWith("-");
		const word = (neg ? cur.slice(1) : cur).toLowerCase();
		const values = fields
			.filter((f) => TEXT_VALUE_KEYS.has(f.key))
			.flatMap((f) =>
				valueCounts(f.key)
					.filter(([v]) => v.toLowerCase().includes(word))
					.slice(0, MAX_TEXT_VALUES)
					.map(([v, c, label]) => valueItem(f.key, v, c, neg, quoteValue(v), label)),
			);
		if (values.length > 0) groups.push({ title: "Values", items: values });
		const ks = word === "" ? fields : fields.filter((f) => f.key.startsWith(word));
		const keyItems = [...fieldItems(ks, neg), ...attributeItems(neg, word)];
		if (keyItems.length > 0) groups.push({ title: "Attributes", items: keyItems });
	}

	const curQuery = queryStr(tokens, applied);
	const pinned = curQuery !== "" && pinnedList.includes(curQuery);

	const onChange = (v: string) => {
		const m = hasBoolean(v) ? null : COMPLETED_TOKEN_RE.exec(v);
		if (m && !insideOpenQuote(v, m.index)) {
			const t: Token = { neg: m[2] === "-", key: m[3] ?? "", value: m[4] ?? "" };
			setTokens([...tokens, t], v.slice(0, v.length - m[0].length + (m[1] ?? "").length));
			setOpen(true);
			return;
		}
		setText(v);
		setOpen(true);
	};

	const onKeyDown: NonNullable<React.ComponentProps<typeof ComboboxChipsInput>["onKeyDown"]> = (e) => {
		if (e.nativeEvent.isComposing) return;
		const highlighted = highlightedRef.current;
		const typingWord = cur.trim() !== "";
		const emptyQuery = text.trim() === "" && tokens.length === 0;
		if (e.key === "Enter" && !(open && highlighted !== undefined && (typingWord || emptyQuery))) {
			e.preventDefault();
			e.preventBaseUIHandler();
			commit();
		} else if (e.key === "Tab" && open && highlighted !== undefined && cur.trim() !== "") {
			e.preventDefault();
			highlighted.apply();
		} else if (e.key === "Backspace" && text === "" && tokens.length > 0) {
			setTokens(tokens.slice(0, -1));
		}
	};

	return (
		<Combobox
			items={groups.flatMap((group) => group.items)}
			filter={null}
			value={null}
			inputValue={text}
			itemToStringLabel={(item: Suggestion) => item.main}
			autoHighlight
			onInputValueChange={(value, details) => {
				if (details.reason === "input-change") onChange(value);
			}}
			onValueChange={(item) => {
				item?.apply();
			}}
			onItemHighlighted={(item) => {
				highlightedRef.current = item;
			}}
			open={open}
			onOpenChange={(next, details) => {
				if (details.reason !== "item-press") setOpen(next);
			}}
		>
			<div ref={anchor} className="relative min-w-0">
				<div
					role="presentation"
					onClick={focusInput}
					className="flex min-h-10.5 cursor-text items-start gap-1.5 rounded-lg border border-line2 bg-raise py-[5px] pr-1.5 pl-3 focus-within:border-fg3 focus-within:shadow-[0_0_0_3px_color-mix(in_oklab,var(--fg)_7%,transparent)]"
				>
					<SearchIcon className="mt-2 mr-0.5 size-3.5 shrink-0 text-fg3" />
					<div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
						{tokens.map((t, i) => (
							<TokenChip
								key={`${String(i)}-${t.key}-${t.value}`}
								token={t}
								reason={support[i]?.ok === true ? null : (support[i]?.reason ?? null)}
								color={t.key === "resource" ? resourceByName.get(t.value)?.color : undefined}
								onFlip={() => {
									setTokens(tokens.map((x, j) => (j === i ? { ...x, neg: !x.neg } : x)));
								}}
								onRemove={() => {
									setTokens(tokens.filter((_, j) => j !== i));
								}}
							/>
						))}
						<ComboboxChipsInput
							ref={inputRef}
							aria-keyshortcuts={searchShortcut ? "/" : undefined}
							onKeyDown={onKeyDown}
							onFocus={() => {
								setNow(Date.now());
								setOpen(true);
							}}
							placeholder={tokens.length > 0 ? "" : placeholder(view, installation)}
							aria-label="Search and filter"
							autoComplete="off"
							spellCheck={false}
							className="h-7.5 min-w-[min(200px,100%)] flex-1 border-0 bg-transparent font-mono text-[12.5px] text-foreground outline-none placeholder:font-sans placeholder:text-[13px] placeholder:text-fg4"
						/>
					</div>
					<div className="flex h-7.5 shrink-0 items-center gap-1.5">
						{(pinned || appliedRecent !== "") && (
							<Button
								variant="ghost"
								size="icon-xs"
								aria-label={pinned ? "Unpin this search" : "Pin this search"}
								title={pinned ? "Unpin this search" : "Pin this search"}
								onClick={(e) => {
									e.stopPropagation();
									savePin(
										{ query: curQuery, pinned: !pinned },
										{
											onSuccess: () => {
												toast.success(pinned ? "Unpinned" : "Pinned");
											},
										},
									);
								}}
								className={cn(pinned ? "text-warn hover:text-warn" : "text-fg3")}
							>
								<StarIcon className={cn("size-[15px]", pinned && "fill-current")} />
							</Button>
						)}
						{curQuery !== "" && (
							<Button
								variant="plain-link"
								onClick={(e) => {
									e.stopPropagation();
									setText("");
									setQuery([], "");
									focusInput();
								}}
								className="px-1 text-[12px] text-fg3"
							>
								Clear
							</Button>
						)}
						{searchShortcut && (
							<Kbd aria-hidden="true" className="size-5.5 shrink-0 justify-center p-0 text-[12.5px]">
								/
							</Kbd>
						)}
					</div>
				</div>
				<ComboboxContent
					anchor={anchor}
					className="w-[min(520px,var(--anchor-width))] min-w-0 p-1.5 data-[chips=true]:min-w-0"
				>
					<ComboboxList aria-label="Suggestions">
						{groups
							.filter((g) => g.items.length > 0)
							.map((g, gi) => (
								<ComboboxGroup
									key={g.title}
									className={cn("flex flex-col", gi > 0 && "mt-1 border-t border-line pt-1")}
								>
									<div className="flex items-center justify-between px-2 pt-1.5 pb-1 text-[11.5px] text-fg3">
										<ComboboxLabel className="p-0 text-[11.5px] text-fg3">{g.title}</ComboboxLabel>
										{g.clear !== undefined && (
											<Button
												variant="plain-link"
												aria-label={g.clear.label}
												className="h-auto p-0 text-[11.5px] text-fg3"
												onClick={() => {
													g.clear?.run();
													focusInput();
												}}
											>
												Clear
											</Button>
										)}
									</div>
									{g.items.map((s) => (
										<ComboboxItem key={s.key} value={s}>
											{s.icon !== undefined && <span className="flex text-fg3">{s.icon}</span>}
											<span className="min-w-0 flex-1 font-mono whitespace-normal [overflow-wrap:anywhere]">
												{s.main}
											</span>
											<span className="max-w-[40%] shrink-0 truncate text-[12px] text-fg3" title={s.hint}>
												{s.hint}
											</span>
											{s.remove !== undefined && (
												<Button
													variant="ghost"
													size="icon-xs"
													aria-label={s.remove.label}
													onClick={(e) => {
														e.stopPropagation();
														s.remove?.run();
														focusInput();
													}}
													className="size-5.5 text-fg4 hover:text-foreground"
												>
													<XIcon className="size-[11px]" />
												</Button>
											)}
										</ComboboxItem>
									))}
								</ComboboxGroup>
							))}
						<ComboboxEmpty className="p-2.5 text-fg3">No matches</ComboboxEmpty>
					</ComboboxList>
					<div className="mt-1 flex flex-wrap items-center gap-1.5 border-t border-line px-2 pt-2 pb-1 text-[11.5px] text-fg3">
						<Kbd>↑↓</Kbd> move <Kbd>enter</Kbd> add <Kbd>-</Kbd> exclude
						{view === "logs" && (
							<>
								<Kbd>@user.id:42</Kbd> JSON field
							</>
						)}
						{view === "traces" && (
							<>
								<Kbd>duration:&gt;500</Kbd> <Kbd>spans:&gt;5</Kbd> compare
							</>
						)}
					</div>
				</ComboboxContent>
			</div>
		</Combobox>
	);
}

/** Shows where the API stopped reading the query, under the bar. */
export function QueryErrorLine({ error, highlightTo }: { error: QueryError; highlightTo?: number }) {
	return (
		<div role="alert" className="flex min-w-0 flex-col gap-1 px-1 text-[12.5px]">
			<span className="text-bad-fg">{error.message}</span>
			<QueryErrorText error={error} highlightTo={highlightTo} />
		</div>
	);
}

export function QueryErrorText({
	error,
	highlightTo,
	className,
}: {
	error: QueryError;
	highlightTo?: number | undefined;
	className?: string;
}) {
	const chars = Array.from(error.query);
	const at = Math.min(error.position - 1, chars.length);
	const end = highlightTo ?? at + 1;
	return (
		<code className={cn("font-mono text-[12px] break-all whitespace-pre-wrap text-fg2", className)}>
			{chars.slice(0, at).join("")}
			<mark className="rounded-[2px] bg-bad-bg px-px text-bad-fg">{chars.slice(at, end).join("") || " "}</mark>
			{chars.slice(end).join("")}
		</code>
	);
}

function TokenChip({
	token,
	reason,
	color,
	onFlip,
	onRemove,
}: {
	token: Token;
	reason: string | null;
	color: string | undefined;
	onFlip: () => void;
	onRemove: () => void;
}) {
	const neg = token.neg;
	const levelDot = token.key === "level" ? levelStyle(queryLevel(token.value)).dot : null;
	const label = `${neg ? "Excluding" : "Only"} ${token.key} ${token.value}`;
	return (
		<span
			data-slot="query-token"
			className={cn(
				"inline-flex h-6.5 max-w-full items-center overflow-hidden rounded-sm border border-line2 bg-panel",
				reason !== null && "opacity-55",
			)}
		>
			<button
				type="button"
				title={reason ?? (neg ? "Excluding. Click to include." : "Click to exclude")}
				aria-label={reason === null ? `${label}. Click to ${neg ? "include" : "exclude"}.` : `${label}. ${reason}.`}
				onClick={(e) => {
					e.stopPropagation();
					onFlip();
				}}
				className={cn(
					"flex h-full min-w-0 items-center gap-[5px] whitespace-nowrap pr-1 pl-2 font-mono text-[12px] focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
					neg ? "text-bad-fg" : "text-foreground",
					reason !== null && "line-through",
				)}
			>
				<span className={neg ? "text-bad-fg" : "text-fg3"}>
					{neg ? "-" : ""}
					{token.key}:
				</span>
				{levelDot !== null && <span className={cn("size-[7px] rounded-[2px]", levelDot)} />}
				{color !== undefined && <Dot color={color} />}
				<span className="truncate" title={token.value}>
					{token.value}
				</span>
			</button>
			<button
				type="button"
				aria-label={`Remove ${token.key} ${token.value}`}
				onClick={(e) => {
					e.stopPropagation();
					onRemove();
				}}
				className="flex h-full w-5 shrink-0 items-center justify-center rounded-none text-fg3 hover:bg-panel2 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
			>
				<XIcon className="size-3" />
			</button>
		</span>
	);
}
