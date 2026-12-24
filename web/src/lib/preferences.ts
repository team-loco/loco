import { useEffect } from "react";
import { callUnaryMethod, createConnectQueryKey, useQuery, useTransport } from "@connectrpc/connect-query";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { getPreferences, updatePreferences } from "@gen/loco/user/v1/user-UserService_connectquery";
import {
	AccountPreferencesSchema,
	GetPreferencesResponseSchema,
	PinnedQueriesSchema,
	WorkspacePreferencesSchema,
	type AccountPreferences,
	type GetPreferencesResponse,
	type WorkspacePreferences,
} from "@gen/loco/user/v1/preferences_pb";
import { create } from "@bufbuild/protobuf";
import { Code } from "@connectrpc/connect";

import type { ObservabilityView } from "@/lib/routes";

import { toastConnectError } from "./error-handler";
import { showToasts } from "./toast";
import { useStoredJSON } from "./useStorage";

type AccountChange = Partial<Omit<AccountPreferences, "$typeName" | "$unknown">>;

/** The cached preferences of one request, and how a save writes them ahead of the API's answer. */
function usePreferencesCache(input: { workspaceId?: string }) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const queryKey = createConnectQueryKey({ schema: getPreferences, input, transport, cardinality: "finite" });
	return {
		transport,
		queryKey,
		read: () => queryClient.getQueryData<GetPreferencesResponse>(queryKey),
		write: async (change: (current: GetPreferencesResponse) => GetPreferencesResponse) => {
			// A read that started before this save would put the previous value back.
			await queryClient.cancelQueries({ queryKey });
			queryClient.setQueryData<GetPreferencesResponse>(queryKey, (data) =>
				change(data ?? create(GetPreferencesResponseSchema)),
			);
		},
		settle: async () => {
			if (queryClient.isMutating({ mutationKey: queryKey }) === 1) await queryClient.invalidateQueries({ queryKey });
		},
	};
}

/** Loads the signed-in person's account preferences, which `useAccountPreferences` reads. */
export function useLoadAccountPreferences(signedIn: boolean): AccountPreferences | undefined {
	const { data, error, isLoadingError } = useQuery(getPreferences, {}, { enabled: signedIn });
	const account = data?.account;
	useEffect(() => {
		showToasts(account?.toasts !== false);
	}, [account?.toasts]);
	useEffect(() => {
		const signedOut = error?.code === Code.Unauthenticated;
		if (isLoadingError && !signedOut) toastConnectError(error, "Could not load your preferences");
	}, [isLoadingError, error]);
	return account;
}

/** The person's account preferences; undefined until they load and for a signed-out visitor. */
export function useAccountPreferences(): AccountPreferences | undefined {
	return useQuery(getPreferences, {}, { enabled: false }).data?.account;
}

/** Saves the account settings a change carries, showing them at once and restoring them when the save fails. */
export function useSaveAccountPreferences() {
	const cache = usePreferencesCache({});
	const show = async (change: AccountChange) => {
		if ("toasts" in change) showToasts(change.toasts !== false);
		await cache.write((data) => ({
			...data,
			account: { ...(data.account ?? create(AccountPreferencesSchema)), ...change },
		}));
	};
	const { mutate } = useMutation({
		mutationKey: cache.queryKey,
		scope: { id: "account-preferences" },
		mutationFn: async (change: AccountChange) =>
			await callUnaryMethod(cache.transport, updatePreferences, { account: change }),
		onMutate: async (change) => {
			const account = cache.read()?.account;
			const before = Object.fromEntries(
				Object.keys(change).map((setting) => [setting, account?.[setting as keyof AccountChange]]),
			) as AccountChange;
			await show(change);
			return before;
		},
		onError: async (error, _, before) => {
			if (before !== undefined) await show(before);
			toastConnectError(error, "Could not save your preference");
		},
		onSettled: cache.settle,
	});
	return mutate;
}

const PINNED = {
	logs: "pinnedLogs",
	metrics: "pinnedMetrics",
	traces: "pinnedTraces",
	events: "pinnedEvents",
} as const satisfies Record<ObservabilityView, keyof WorkspacePreferences>;
const MAX_PINNED = 10;
const NO_PINS: string[] = [];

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
	const cache = usePreferencesCache(input);
	const { data } = useQuery(getPreferences, input, { enabled: !installation });
	const pins = (queries: string[]) => ({ [field]: create(PinnedQueriesSchema, { queries }) });
	const show = async (change: PinChange) => {
		await cache.write((current) => {
			const workspace = current.workspace ?? create(WorkspacePreferencesSchema);
			return { ...current, workspace: { ...workspace, ...pins(withPin(workspace[field]?.queries ?? [], change)) } };
		});
	};
	const { mutate } = useMutation({
		mutationKey: cache.queryKey,
		scope: { id: "pinned-queries" },
		mutationFn: async (change: PinChange) => {
			// A save replaces the whole list, so it starts from the one another tab or computer may have changed.
			const latest = await callUnaryMethod(cache.transport, getPreferences, input);
			const queries = withPin(latest.workspace?.[field]?.queries ?? [], change);
			await callUnaryMethod(cache.transport, updatePreferences, { workspaceId, workspace: pins(queries) });
		},
		onMutate: show,
		onError: async (error, { query, pinned }) => {
			await show({ query, pinned: !pinned });
			toastConnectError(error, pinned ? "Could not pin the search" : "Could not unpin the search");
		},
		onSettled: cache.settle,
	});
	if (!installation) return [data?.workspace?.[field]?.queries ?? NO_PINS, mutate];
	return [
		stored,
		(change, options) => {
			if (store((list) => withPin(list, change))) options?.onSuccess();
		},
	];
}
