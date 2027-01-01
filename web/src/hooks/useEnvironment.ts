import { useQuery } from "@connectrpc/connect-query";
import { type Environment } from "@gen/loco/environment/v1/environment_pb";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { useQueryState } from "nuqs";
import { useEffect, useRef } from "react";
import { useLocation, useNavigate } from "react-router";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { showsEnvironment } from "@/lib/routes";
import { useStoredValue } from "@/lib/useStorage";

const storageKey = (workspaceId: string) => `loco:env:v1:${workspaceId}`;

/** The workspace's environments; `enabled` false for a page with no workspace, which then lists none. */
export function useEnvironments(enabled = true) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const scopes = useMyScopes();
	const [envParam] = useQueryState("env");
	const grants =
		activeOrgId !== null && activeWorkspaceId !== null
			? scopes.resourceGrants(activeOrgId, activeWorkspaceId)
			: undefined;
	// GetScopes does not say which workspace a granted resource is in; only a grant in this
	// workspace lets the user list its environments.
	const hasResourceGrants = typeof grants === "object" && grants.length > 0;
	const grantedResources = useQuery(
		listWorkspaceResources,
		{ workspaceId: activeWorkspaceId ?? "", pageSize: 1 },
		{ enabled: enabled && hasResourceGrants && activeWorkspaceId !== null },
	);
	const grantedInWorkspace = (grantedResources.data?.resources.length ?? 0) > 0;
	const inWorkspace = activeOrgId !== null && activeWorkspaceId !== null;
	const canListEnvironments =
		inWorkspace && (scopes.holds(activeOrgId, activeWorkspaceId, Scope.READ) || grantedInWorkspace);
	const {
		data,
		isLoading: environmentsLoading,
		error: queryError,
		isFetching,
		errorUpdatedAt,
		dataUpdatedAt,
		refetch,
	} = useQuery(
		listEnvironments,
		{ workspaceId: activeWorkspaceId ?? "" },
		// A page that shows a loading state for this list unmounts its readers, so a retry on mount never ends.
		{ enabled: enabled && canListEnvironments, retryOnMount: false },
	);
	const error = useHeldError(queryError, retrying({ isFetching, errorUpdatedAt, dataUpdatedAt }));
	const environments = data?.environments ?? [];

	const [storedEnv] = useStoredValue(storageKey(activeWorkspaceId ?? ""), "");
	const requested = envParam ?? (activeWorkspaceId !== null && storedEnv !== "" ? storedEnv : null);
	const { pathname } = useLocation();
	const found = environments.find((e) => e.slug === requested || e.id === requested);
	const unlisted = environments.length > 0 && found === undefined ? envParam : null;
	// The environment the address names, when this page shows one and the list does not have it.
	const missing = unlisted !== null && showsEnvironment(pathname) ? unlisted : undefined;
	const active: Environment | undefined = missing === undefined ? (found ?? environments[0]) : undefined;

	const grantsLoading = hasResourceGrants && grantedResources.isLoading;
	const listLoading = environmentsLoading && error === null;
	return {
		environments,
		active,
		requested,
		missing,
		error,
		refetch,
		// A disabled query reports loading while another view fetches the same list.
		isLoading: scopes.isLoading || grantsLoading || listLoading,
	};
}

/**
 * Opens another environment on the same page. The router makes the move, which lets a page with unsaved changes
 * ask first; the workspace remembers the environment once it is open.
 */
export function useSwitchEnvironment(active: Environment | undefined) {
	const { activeWorkspaceId } = useOrgWorkspace();
	const [, storeEnv] = useStoredValue(storageKey(activeWorkspaceId ?? ""), "");
	const navigate = useNavigate();
	const { search, hash } = useLocation();
	const chosenRef = useRef<string>(null);
	const opened = active?.slug;
	useEffect(() => {
		if (opened === undefined || chosenRef.current !== opened) return;
		chosenRef.current = null;
		storeEnv(opened);
	}, [opened, storeEnv]);
	return (env: Environment) => {
		chosenRef.current = env.slug;
		const params = new URLSearchParams(search);
		params.set("env", env.slug);
		void navigate({ search: params.toString(), hash }, { preventScrollReset: true });
	};
}

/** Writes the active environment into the URL once environments load and remembers it for the workspace. */
export function useEnvironmentInUrl() {
	const { active, isLoading, error, refetch } = useEnvironments();
	const { activeWorkspaceId } = useOrgWorkspace();
	const [, storeEnv] = useStoredValue(storageKey(activeWorkspaceId ?? ""), "");
	const [env, setEnv] = useQueryState("env");
	const name = active?.slug;
	const { pathname } = useLocation();
	const askedOnRef = useRef(pathname);
	const failed = error !== null;
	// A failed list does not retry on mount, so moving to another page asks again.
	useEffect(() => {
		if (askedOnRef.current === pathname) return;
		askedOnRef.current = pathname;
		if (failed) void refetch();
	}, [pathname, failed, refetch]);
	useEffect(() => {
		// The browser is already on another path whose page is still loading; that page writes its own env.
		if (pathname !== window.location.pathname) return;
		if (isLoading || name === undefined) return;
		if (env !== name) void setEnv(name, { history: "replace" });
		else if (activeWorkspaceId !== null) storeEnv(name);
	}, [isLoading, name, env, setEnv, pathname, activeWorkspaceId, storeEnv]);
}
