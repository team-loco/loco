import { useSearchShortcut } from "@/hooks/useSearchShortcut";
import { useQueryClient } from "@tanstack/react-query";
import { PlusIcon, SearchXIcon, XIcon } from "lucide-react";
import { useState, type ReactNode } from "react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { toast } from "@/lib/toast";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { listTokens } from "@gen/loco/token/v1/token-TokenService_connectquery";
import { EntityType, type Token } from "@gen/loco/token/v1/token_pb";
import { createConnectQueryKey, useQuery } from "@connectrpc/connect-query";

import { DocsButton } from "@/components/design/DocsButton";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { LimitCount, LimitedAction } from "@/components/design/LimitedAction";
import { Page, PageHeader, Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { SearchInput } from "@/components/design/SearchInput";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useNow } from "@/hooks/useNow";
import { useOrgLimits } from "@/hooks/useOrgLimits";
import { limitReason, limitUsage } from "@/lib/limits";
import { usePagedRows } from "@/lib/paging";
import { tsMs } from "@/lib/time";

import { DOCS_URL } from "./splash/links";
import { CreateTokenDrawer } from "./tokens/CreateTokenDrawer";
import type { CreateDraft } from "./tokens/CreateTokenDrawer";
import { ownerIcon } from "./tokens/icons";
import {
	heldLevel,
	matchesQuery,
	OWNER_KEYS,
	OWNER_TITLE,
	duplicateLevel,
	tokenGrants,
	tokenStatus,
} from "./tokens/model";
import type { OwnerKey } from "./tokens/model";
import type { AccessItem } from "./tokens/AccessPicker";
import { RevokeDialog } from "./tokens/RevokeDialog";
import { TokenTable } from "./tokens/TokenTable";
import { useTokenCreators } from "./tokens/useTokenCreators";
import { useTokenData } from "./tokens/useTokenData";
import type { Owner } from "./tokens/useTokenData";
import { InlineCode, withCode } from "@/components/design/InlineCode";

const PAGE_SIZES = [25, 50, 100] as const;
const NOW_TICK_MS = 60_000;
const NEW_PARAM = "new";
const TOKEN_DOCS = `${DOCS_URL}/operations/access/#deploy-from-ci-with-an-api-token`;

const TOKENS_PARAMS = {
	owner: parseAsStringLiteral(OWNER_KEYS).withDefault("ws"),
	[NEW_PARAM]: parseAsStringLiteral(["1"]),
	q: parseAsString.withDefault(""),
};

function firstRun(owner: Owner): { title: string; body: ReactNode } {
	switch (owner.key) {
		case "org":
			return {
				title: "No organization tokens yet",
				body: (
					<>
						Organization tokens belong to <InlineCode>{owner.label}</InlineCode>, so automation keeps working when
						people leave.
					</>
				),
			};
		case "ws":
			return {
				title: "No workspace tokens yet",
				body: (
					<>
						Workspace tokens let CI deploy to <InlineCode>{owner.label}</InlineCode>, or to just a few of its resources.
					</>
				),
			};
		case "user":
			return {
				title: "No personal tokens yet",
				body: "Personal tokens act as you, for scripts on your own machine.",
			};
	}
}

export function Tokens() {
	const searchRef = useSearchShortcut();
	const [{ owner: ownerKey, [NEW_PARAM]: createLinked, q }, setParams] = useQueryStates(TOKENS_PARAMS, {
		history: "replace",
	});
	const data = useTokenData();
	const { activeOrgId } = useOrgWorkspace();
	const limits = useOrgLimits(activeOrgId ?? "");
	const config = useQuery(getConfig, {});
	const queryClient = useQueryClient();
	const now = useNow(NOW_TICK_MS).getTime();
	const [draft, setDraft] = useState<CreateDraft | null>(null);
	const [viewing, setViewing] = useState<Token | null>(null);
	const [revoking, setRevoking] = useState<Token | null>(null);
	// Duplicating waits for the token's entities and their parents, which decide the access the copy keeps.
	const [duplicating, setDuplicating] = useState<Token | null>(null);

	const current = data.owners[ownerKey];
	const { owner, tokens } = current;
	const creators = useTokenCreators(owner);
	const query = q.trim().toLowerCase();
	const rows = tokens
		.filter((t) => matchesQuery(data.entities, t, query, creators.get(t.createdBy)?.name))
		.toSorted((a, b) => {
			const ea = tokenStatus(a, now) === "expired" ? 1 : 0;
			const eb = tokenStatus(b, now) === "expired" ? 1 : 0;
			if (ea !== eb) return ea - eb;
			return tsMs(a.expiresAt) - tsMs(b.expiresAt);
		});
	const paged = usePagedRows(owner.canList ? rows : [], PAGE_SIZES);
	const liveCount = (k: OwnerKey) => data.owners[k].tokens.filter((t) => tokenStatus(t, now) !== "expired").length;
	const anyLoading = data.scopesLoading || OWNER_KEYS.some((k) => data.owners[k].isLoading);

	const setOwner = (next: OwnerKey) => {
		setViewing(null);
		void setParams({ owner: next });
		paged.reset();
	};

	const invalidate = async () => {
		const key = createConnectQueryKey({ schema: listTokens, cardinality: "finite" });
		await queryClient.invalidateQueries({ queryKey: key });
	};

	const duplicateDraft = (token: Token): CreateDraft => {
		const items: AccessItem[] = [];
		for (const [key, scopes] of tokenGrants(token)) {
			const node = data.known.get(key);
			if (node === undefined) continue;
			const level = duplicateLevel(node.kind, scopes);
			const max = heldLevel(data.held, node);
			if (level === 0 || max === 0) continue;
			items.push({ node, level: level > max ? max : level });
		}
		return { owner: ownerKey, name: `${token.name}-copy`, items };
	};
	if (duplicating !== null && !data.entitiesLoading) {
		setDraft(duplicateDraft(duplicating));
		setDuplicating(null);
	}

	// The command palette links to ?new=1 to open the create drawer.
	const shownDraft =
		draft ?? (createLinked !== null && owner.canCreate ? { owner: ownerKey, name: "", items: [] } : null);

	const openCreate = () => {
		setDraft({ owner: ownerKey, name: "", items: [] });
	};
	const tokenLimit =
		owner.entityType === EntityType.USER ? config.data?.countLimits?.tokensPerEntity : limits?.tokensPerEntity;
	const noun = ownerKey === "user" ? "personal tokens" : "tokens";
	const usage =
		current.isLoading || current.error
			? null
			: limitUsage(liveCount(ownerKey), tokenLimit, noun, OWNER_TITLE[ownerKey].toLowerCase());
	const createBlocked = owner.canCreate ? limitReason(usage) : owner.createHint;
	const newTokenButton = (
		<Button disabled={createBlocked !== null} onClick={openCreate}>
			<PlusIcon />
			New token
		</Button>
	);

	const listError = current.error ?? data.scopesError;
	const firstRunEmpty = owner.canList && (listError === null || listError === undefined) && tokens.length === 0;
	const intro = firstRun(owner);
	const empty = (() => {
		if (!owner.canList) {
			if (data.scopesLoading) return null;
			return <div className="py-7 text-center text-fg3">{`You don't have access to ${owner.label} tokens.`}</div>;
		}
		if (firstRunEmpty) {
			return (
				<EmptyHero title={intro.title} subtitle={intro.body} className="rounded-none">
					<span className="flex flex-wrap justify-center gap-2">
						<LimitedAction reason={createBlocked}>{newTokenButton}</LimitedAction>
						<DocsButton href={TOKEN_DOCS} />
					</span>
				</EmptyHero>
			);
		}
		if (tokens.length > 0) {
			return (
				<EmptyState
					icon={<SearchXIcon />}
					title="No tokens match"
					query={q.trim()}
					action={
						<Button
							variant="outline"
							onClick={() => {
								void setParams({ q: null });
							}}
						>
							<XIcon />
							Clear search
						</Button>
					}
				/>
			);
		}
		return null;
	})();

	return (
		<Page>
			<PageHeader
				title={
					<>
						Tokens
						{!anyLoading && <LimitCount usage={usage} />}
					</>
				}
				actions={<LimitedAction reason={createBlocked}>{newTokenButton}</LimitedAction>}
			/>
			<Section
				loading={current.isLoading}
				filters={
					<ToggleGroup
						variant="segmented"
						aria-label="Owner"
						className="max-w-full overflow-x-auto"
						value={[ownerKey]}
						onValueChange={(v: string[]) => {
							const next = OWNER_KEYS.find((k) => k === v[0]);
							if (next !== undefined) setOwner(next);
						}}
					>
						{OWNER_KEYS.map((k) => {
							const o = data.owners[k];
							const count = o.owner.canList && !o.isLoading ? liveCount(k) : undefined;
							return (
								<ToggleGroupItem
									key={k}
									value={k}
									title={o.owner.label}
									count={count}
									className="[&_svg]:size-[13px] [&_svg]:text-fg3"
								>
									{ownerIcon(k)}
									{OWNER_TITLE[k]}
								</ToggleGroupItem>
							);
						})}
					</ToggleGroup>
				}
				search={
					<SearchInput
						ref={searchRef}
						aria-keyshortcuts="/"
						value={q}
						onChange={(e) => {
							void setParams({ q: e.target.value });
							paged.reset();
						}}
						onClear={() => {
							void setParams({ q: null });
							paged.reset();
						}}
						placeholder="Search by name, creator or access"
						aria-label="Search tokens"
					/>
				}
			>
				{listError !== null && listError !== undefined ? (
					<ErrorState
						error={listError}
						what="tokens"
						rpc={listTokens}
						onRetry={current.refetch}
						className="rounded-none border-t border-line2"
					/>
				) : (
					<>
						<TokenTable
							tokens={paged.rows}
							creators={creators}
							entities={data.entities}
							now={now}
							isLoading={current.isLoading}
							empty={empty}
							canDuplicate={owner.canCreate}
							canRevoke={owner.canCreate || owner.key === "user"}
							onView={setViewing}
							onDuplicate={setDuplicating}
							onRevoke={setRevoking}
						/>
						<Pager {...paged.pager} />
					</>
				)}
			</Section>
			<CreateTokenDrawer
				draft={shownDraft}
				viewing={viewing === null ? null : { token: viewing, owner: ownerKey }}
				data={data}
				now={now}
				onClose={() => {
					setDraft(null);
					setViewing(null);
					void setParams({ [NEW_PARAM]: null });
				}}
				onCreated={() => void invalidate()}
				onOwner={(created) => {
					if (created !== ownerKey) setOwner(created);
				}}
			/>
			<RevokeDialog
				token={revoking}
				now={now}
				onClose={() => {
					setRevoking(null);
				}}
				onRevoked={(name) => {
					setRevoking(null);
					toast.success(withCode`Revoked ${name}`);
					void invalidate();
				}}
			/>
		</Page>
	);
}
