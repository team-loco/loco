import { createContext, use, useEffect } from "react";
import { callUnaryMethod, createConnectQueryKey, useQuery, useTransport } from "@connectrpc/connect-query";
import { useMutation, useMutationState, useQueryClient } from "@tanstack/react-query";
import { getPreferences, updatePreferences } from "@gen/loco/user/v1/user-UserService_connectquery";
import {
	AccountPreferencesSchema,
	EnvironmentPreferencesSchema,
	PinnedQueriesSchema,
	WorkspacePreferencesSchema,
	type AccountPreferences,
	type DashboardWidget,
	type GetPreferencesResponse,
	type WorkspacePreferences,
} from "@gen/loco/user/v1/preferences_pb";
import { create } from "@bufbuild/protobuf";
import { Code } from "@connectrpc/connect";

import { useHeldRead } from "@/hooks/useHeldError";
import type { ObservabilityView } from "@/lib/routes";

import { toastConnectError } from "./error-handler";
import { showToasts } from "./toast";
import { useStoredJSON } from "./useStorage";

type AccountChange = Partial<Omit<AccountPreferences, "$typeName" | "$unknown">>;

/** The preferences the API confirmed for one request. Saves still under way are laid over them on screen. */
function useConfirmedPreferences(input: { workspaceId?: string; environmentId?: string }) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const queryKey = createConnectQueryKey({ schema: getPreferences, input, transport, cardinality: "finite" });
	return {
		transport,
		queryClient,
		queryKey,
		/** Applies a change the API saved. */
		confirm: async (change: (current: GetPreferencesResponse) => GetPreferencesResponse) => {
			const filter = { queryKey, exact: true };
			// A read that started before the save would put the previous value back.
			await queryClient.cancelQueries(filter);
			const confirmed = queryClient.setQueryData<GetPreferencesResponse>(queryKey, (data) => data && change(data));
			const read = queryClient.invalidateQueries(filter);
			// Before the first load only the save under way holds the change, so it lasts until the read ends.
			if (confirmed === undefined) await read;
		},
	};
}

const SAVE_ACCOUNT = ["save-account-preferences"];

function withChanges(account: AccountPreferences | undefined, changes: AccountChange[]) {
	if (changes.length === 0) return account;
	return Object.assign({ ...(account ?? create(AccountPreferencesSchema)) }, ...changes) as AccountPreferences;
}

/** Loads the signed-in person's account preferences for the page's `AccountPreferencesContext`. */
export function useLoadAccountPreferences(signedIn: boolean): AccountPreferences | undefined {
	const { data, error, isLoadingError } = useQuery(getPreferences, {}, { enabled: signedIn });
	const saving = useMutationState({
		filters: { mutationKey: SAVE_ACCOUNT, status: "pending" },
		select: (mutation) => mutation.state.variables as AccountChange,
	});
	const account = withChanges(data?.account, saving);
	const toasts = account?.toasts !== false;
	useEffect(() => {
		showToasts(toasts);
	}, [toasts]);
	useEffect(() => {
		const signedOut = error?.code === Code.Unauthenticated;
		if (isLoadingError && !signedOut) toastConnectError(error, "Could not load your preferences");
	}, [isLoadingError, error]);
	return account;
}

export const AccountPreferencesContext = createContext<AccountPreferences | undefined>(undefined);

/** The person's account preferences; undefined until they load and for a signed-out visitor. */
export function useAccountPreferences(): AccountPreferences | undefined {
	return use(AccountPreferencesContext);
}

/** Saves the account settings a change carries. They show while the save runs, and stay once it succeeds. */
export function useSaveAccountPreferences() {
	const { transport, confirm } = useConfirmedPreferences({});
	const { mutate } = useMutation({
		mutationKey: SAVE_ACCOUNT,
		scope: { id: "account-preferences" },
		mutationFn: async (change: AccountChange) =>
			await callUnaryMethod(transport, updatePreferences, { account: change }),
		onSuccess: async (_, change) => {
			await confirm((current) => ({
				...current,
				account: { ...(current.account ?? create(AccountPreferencesSchema)), ...change },
			}));
			if ("toasts" in change) showToasts(change.toasts !== false);
		},
		onError: (error, change) => {
			// The message shows even when the toasts setting itself is what failed to save.
			const before = "toasts" in change ? showToasts(true) : undefined;
			toastConnectError(error, "Could not save your preference");
			if (before !== undefined) showToasts(before);
		},
	});
	return mutate;
}

/** The key of an environment's layout saves, so any caller can read the layouts still being saved. */
export function dashboardLayoutKey(environmentId: string): readonly unknown[] {
	return ["dashboard-layout", environmentId];
}

/**
 * The person's dashboard layout of an environment, the widgets that can be added to it, and the save
 * that replaces it with a list of widgets, or with none named returns it to the default.
 */
export function useDashboardLayout(environmentId: string) {
	const input = { environmentId };
	const { transport, queryClient, queryKey, confirm } = useConfirmedPreferences(input);
	const query = useQuery(getPreferences, input);
	const { data, refetch } = query;
	const error = useHeldRead(query);
	const save = useMutation({
		mutationKey: dashboardLayoutKey(environmentId),
		// Saves replace the whole layout, so they reach the API in the order they were made.
		scope: { id: "dashboard-layout" },
		mutationFn: async (widgets: DashboardWidget[] | undefined) =>
			await callUnaryMethod(
				transport,
				updatePreferences,
				widgets === undefined
					? { environmentId, resetDashboard: true }
					: { environmentId, environment: { dashboard: { widgets } } },
			),
		onSuccess: async (_, widgets) => {
			// Only the API knows the default layout, so the old one leaves the screen until it is read.
			if (widgets === undefined) {
				await queryClient.resetQueries({ queryKey, exact: true });
				return;
			}
			const environment = create(EnvironmentPreferencesSchema, { dashboard: { widgets } });
			await confirm((current) => ({ ...current, environment }));
		},
	});
	return {
		saved: data === undefined ? undefined : (data.environment?.dashboard?.widgets ?? []),
		defaults: data?.widgetDefaults ?? [],
		error,
		refetch,
		save,
	};
}

const PINNED = {
	logs: "pinnedLogs",
	metrics: "pinnedMetrics",
	traces: "pinnedTraces",
	events: "pinnedEvents",
} as const satisfies Record<ObservabilityView, keyof WorkspacePreferences>;
const MAX_PINNED = 10;

interface PinChange {
	query: string;
	pinned: boolean;
}

function withPin(list: string[], { query, pinned }: PinChange): string[] {
	const others = list.filter((item) => item !== query);
	return pinned ? [query, ...others].slice(0, MAX_PINNED) : others;
}

function storedPins(value: unknown): string[] {
	return Array.isArray(value) && value.every((item) => typeof item === "string") ? value : [];
}

/**
 * The searches a person pinned to a workspace's view, and how to pin and unpin one. The installation's
 * own views have no workspace and keep their pins in the browser.
 */
export function usePinnedQueries(
	workspaceId: string,
	view: ObservabilityView,
): [string[], (change: PinChange, options?: { onSuccess: () => void }) => void] {
	const field = PINNED[view];
	const installation = workspaceId === "";
	const [stored, store] = useStoredJSON(installation ? `loco:pinned-queries:v1:/:${view}` : null, storedPins);
	const input = { workspaceId };
	const { transport, confirm } = useConfirmedPreferences(input);
	const { data } = useQuery(getPreferences, input, { enabled: !installation });
	const mutationKey = ["save-pinned-query", workspaceId, view];
	const saving = useMutationState({
		filters: { mutationKey, status: "pending" },
		select: (mutation) => mutation.state.variables as PinChange,
	});
	const { mutate } = useMutation({
		mutationKey,
		scope: { id: "pinned-queries" },
		mutationFn: async (change: PinChange) => {
			// A save replaces the whole list, so it starts from the one another tab or computer may have changed.
			const latest = await callUnaryMethod(transport, getPreferences, input);
			const queries = withPin(latest.workspace?.[field]?.queries ?? [], change);
			const pins = { [field]: create(PinnedQueriesSchema, { queries }) };
			await callUnaryMethod(transport, updatePreferences, { workspaceId, workspace: pins });
			return pins;
		},
		onSuccess: async (pins) => {
			await confirm((current) => ({
				...current,
				workspace: { ...(current.workspace ?? create(WorkspacePreferencesSchema)), ...pins },
			}));
		},
		onError: (error, { pinned }) => {
			toastConnectError(error, pinned ? "Could not pin the search" : "Could not unpin the search");
		},
	});
	if (!installation) return [saving.reduce(withPin, data?.workspace?.[field]?.queries ?? []), mutate];
	return [
		stored,
		(change, options) => {
			if (store((list) => withPin(list, change))) options?.onSuccess();
		},
	];
}
