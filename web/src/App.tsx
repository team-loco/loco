import { AuthProvider } from "@/auth/AuthProvider";
import { PageTitle } from "@/components/PageTitle";
import { ProtectedRoute } from "@/components/ProtectedRoute";
import { PageLoading } from "@/components/design/Page";
import { Toaster } from "@/components/design/Sonner";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { Login } from "@/pages/Login";
import { AuthCallback } from "@/pages/auth/AuthCallback";
import { CliDevice } from "@/pages/cli/CliDevice";
import { CliLogin } from "@/pages/cli/CliLogin";
import { EnvironmentNotFound } from "@/pages/EnvironmentNotFound";
import { ResourceTitle } from "@/pages/resource/ResourceTitle";
import { Splash } from "@/pages/Splash";
import { createConnectQueryKey, TransportProvider, useQuery } from "@connectrpc/connect-query";
import { whoAmI } from "@gen/loco/user/v1/user-UserService_connectquery";
import { listOrgWorkspaces } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { lazy, Suspense } from "react";
import { ErrorBoundary } from "@/components/ErrorBoundary";
import { AppLoaderProvider, AppLoading } from "@/context/AppLoader";
import { NuqsAdapter } from "nuqs/adapters/react-router/v8";
import {
	createBrowserRouter,
	Navigate,
	Outlet,
	Route,
	RouterProvider,
	Routes,
	useLocation,
	useParams,
} from "react-router";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironmentInUrl, useEnvironments, useSwitchEnvironment } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { notFound } from "@/lib/not-found";
import { SYSTEM_VIEW_TITLE } from "@/lib/system";
import {
	accountSettingsPath,
	newResourcePath,
	PROFILE_PATH,
	settingsPath,
	SYSTEM_OBSERVABILITY_VIEWS,
} from "@/lib/routes";

import { MUTATION_DEFAULTS, shareRecentAnswers } from "@/lib/query-policy";
import { followRouter, loadPage } from "@/lib/lazy-pages";
import { keepSharedLayout } from "@/lib/shared-layout";

const Deployments = lazy(async () => ({ default: (await loadPage("Deployments")).Deployments }));
const Dashboard = lazy(async () => ({ default: (await loadPage("Dashboard")).Dashboard }));
const ServiceMap = lazy(async () => ({ default: (await loadPage("ServiceMap")).ServiceMap }));
const Resources = lazy(async () => ({ default: (await loadPage("Resources")).Resources }));
const Resource = lazy(async () => ({ default: (await loadPage("Resource")).Resource }));
const Observability = lazy(async () => ({ default: (await loadPage("Observability")).Observability }));
const Webhooks = lazy(async () => ({ default: (await loadPage("Webhooks")).Webhooks }));
const Previews = lazy(async () => ({ default: (await loadPage("Previews")).Previews }));
const Secrets = lazy(async () => ({ default: (await loadPage("Secrets")).Secrets }));
const Settings = lazy(async () => ({ default: (await loadPage("Settings")).Settings }));
const Team = lazy(async () => ({ default: (await loadPage("Team")).Team }));
const Audit = lazy(async () => ({ default: (await loadPage("Audit")).Audit }));
const Tokens = lazy(async () => ({ default: (await loadPage("Tokens")).Tokens }));
const Organizations = lazy(async () => ({ default: (await loadPage("Organizations")).Organizations }));
const PersonalSettings = lazy(async () => ({ default: (await loadPage("Settings")).PersonalSettings }));
const SystemWebhooks = lazy(async () => ({ default: (await loadPage("System")).SystemWebhooks }));
const SystemStorage = lazy(async () => ({ default: (await loadPage("System")).SystemStorage }));
const SystemOverview = lazy(async () => ({ default: (await loadPage("System")).SystemOverview }));
const SystemClusters = lazy(async () => ({ default: (await loadPage("System")).SystemClusters }));
const SystemClusterDetail = lazy(async () => ({ default: (await loadPage("System")).SystemClusterDetail }));
const SystemControlPlane = lazy(async () => ({ default: (await loadPage("System")).SystemControlPlane }));
const SystemOrgs = lazy(async () => ({ default: (await loadPage("System")).SystemOrgs }));
const SystemOrgDetail = lazy(async () => ({ default: (await loadPage("System")).SystemOrgDetail }));
const SystemObservability = lazy(async () => ({ default: (await loadPage("System")).SystemObservability }));
const SystemAddCluster = lazy(async () => ({ default: (await loadPage("System")).SystemAddCluster }));
const SystemOperators = lazy(async () => ({ default: (await loadPage("System")).SystemOperators }));
const SystemUsers = lazy(async () => ({ default: (await loadPage("System")).SystemUsers }));
const GitHubSetup = lazy(async () => ({ default: (await loadPage("GitHubSetup")).GitHubSetup }));
const DashboardRedirect = lazy(async () => ({ default: (await loadPage("DashboardRedirect")).DashboardRedirect }));

import { onSessionExpired, transport } from "./auth/connect-transport";

const queryClient = new QueryClient({
	defaultOptions: {
		queries: {
			retry: false,
			gcTime: 1000 * 60 * 60 * 24,
		},
		mutations: MUTATION_DEFAULTS,
	},
});

onSessionExpired(() => {
	void queryClient.invalidateQueries(
		{ queryKey: createConnectQueryKey({ schema: whoAmI, cardinality: undefined }) },
		{ cancelRefetch: false },
	);
});

shareRecentAnswers(queryClient);

// Non-shallow updates keep React Router's location in step, and push matches its setSearchParams default.
const NUQS_DEFAULTS = { shallow: false, history: "push" } as const;

function NewResourceRedirect() {
	const { orgId = "", workspaceId = "" } = useParams();
	return <Navigate to={newResourcePath(orgId, workspaceId, useLocation().search)} replace />;
}

function OrgRedirect({ to }: { to: "team" | "settings" }) {
	const { hash } = useLocation();
	const { orgId } = useParams();
	const { activeOrgId, workspacesSettled } = useOrgWorkspace();
	const scopes = useMyScopes();
	const org = orgId ?? activeOrgId;
	const first = useQuery(
		listOrgWorkspaces,
		{ orgId: org ?? "", pageSize: 1 },
		{ enabled: to === "settings" && org !== null && !scopes.isLoading && scopes.orgMember(org) },
	);
	if (!workspacesSettled || scopes.isLoading || first.isLoading) return <PageLoading />;
	if (org === null) return <Navigate to="/organizations" replace />;
	if (to === "team") return <Navigate to={`/org/${org}/team`} replace />;
	const ws = first.data?.workspaces[0]?.id;
	if (ws === undefined) return <Navigate to="/organizations" replace />;
	return <Navigate to={`${settingsPath(org, ws, "org")}${hash}`} replace />;
}

function WorkspaceRoutes() {
	useEnvironmentInUrl();
	const { active, missing } = useEnvironments();
	const switchEnvironment = useSwitchEnvironment(active);
	if (missing === undefined) return <Outlet />;
	return <EnvironmentNotFound key={missing} name={missing} onOpen={switchEnvironment} />;
}

function NoRoute(): never {
	notFound();
}

function ProfileRedirect() {
	const { activeOrgId, activeWorkspaceId, workspacesSettled } = useOrgWorkspace();
	if (!workspacesSettled) return <PageLoading />;
	const to = accountSettingsPath(activeOrgId, activeWorkspaceId);
	if (to !== PROFILE_PATH) return <Navigate to={to} replace />;
	return (
		<>
			<PageTitle title="Settings" />
			<PersonalSettings />
		</>
	);
}

export function AppRoutes() {
	return (
		<Suspense fallback={<AppLoading />}>
			<Routes>
				{/* Public routes */}
				<Route path="/" element={<Splash />} />
				<Route
					path="/login"
					element={
						<>
							<PageTitle title="Sign in" />
							<Login />
						</>
					}
				/>
				<Route path="/auth/callback" element={<AuthCallback />} />
				<Route
					path="/cli/login"
					element={
						<>
							<PageTitle title="Sign in to the CLI" />
							<CliLogin />
						</>
					}
				/>
				<Route
					path="/cli/device"
					element={
						<>
							<PageTitle title="Sign in a device" />
							<CliDevice />
						</>
					}
				/>
				<Route path="/onboarding" element={<Navigate to="/dashboard" replace />} />

				<Route element={<ProtectedRoute />}>
					<Route path="/dashboard" element={<DashboardRedirect />} />
					<Route
						path="/organizations"
						element={
							<>
								<PageTitle title="Organizations" />
								<Organizations />
							</>
						}
					/>
					<Route
						path="/github/setup"
						element={
							<>
								<PageTitle title="Connect GitHub" />
								<GitHubSetup />
							</>
						}
					/>
					<Route path="/profile" element={<ProfileRedirect />} />
					<Route
						path="/tokens"
						element={
							<>
								<PageTitle title="Tokens" />
								<Tokens />
							</>
						}
					/>
					<Route path="/team" element={<OrgRedirect to="team" />} />
					<Route
						path="/org/:orgId/team"
						element={
							<>
								<PageTitle title="Team" />
								<Team />
							</>
						}
					/>
					<Route
						path="/org/:orgId/audit"
						element={
							<>
								<PageTitle title="Audit log" />
								<Audit />
							</>
						}
					/>
					<Route path="/org/:orgId/settings" element={<OrgRedirect to="settings" />} />

					<Route path="/system">
						<Route
							path="webhooks"
							element={
								<>
									<PageTitle title="Webhooks" />
									<SystemWebhooks />
								</>
							}
						/>
						<Route
							path="audit"
							element={
								<>
									<PageTitle title="System audit log" />
									<Audit system />
								</>
							}
						/>
						<Route
							index
							element={
								<>
									<PageTitle title="System" />
									<SystemOverview />
								</>
							}
						/>
						<Route
							path="clusters"
							element={
								<>
									<PageTitle title="Clusters" />
									<SystemClusters />
								</>
							}
						/>
						<Route
							path="clusters/new"
							element={
								<>
									<PageTitle title="Add cluster" />
									<SystemAddCluster />
								</>
							}
						/>
						<Route
							path="storage"
							element={
								<>
									<PageTitle title="Storage" />
									<SystemStorage />
								</>
							}
						/>
						<Route
							path="operators"
							element={
								<>
									<PageTitle title="Operators" />
									<SystemOperators />
								</>
							}
						/>
						<Route
							path="users"
							element={
								<>
									<PageTitle title="Users" />
									<SystemUsers />
								</>
							}
						/>
						<Route
							path="clusters/control-plane"
							element={
								<>
									<PageTitle title="Control plane" />
									<SystemControlPlane />
								</>
							}
						/>
						<Route
							path="clusters/:clusterId"
							element={
								<>
									<PageTitle title="Cluster" />
									<SystemClusterDetail />
								</>
							}
						/>
						<Route
							path="orgs"
							element={
								<>
									<PageTitle title="Organizations" />
									<SystemOrgs />
								</>
							}
						/>
						<Route
							path="orgs/:orgId"
							element={
								<>
									<PageTitle title="Organization" />
									<SystemOrgDetail />
								</>
							}
						/>
						{SYSTEM_OBSERVABILITY_VIEWS.map((view) => (
							<Route
								key={view}
								path={view}
								element={
									<>
										<PageTitle title={SYSTEM_VIEW_TITLE[view]} />
										<SystemObservability view={view} />
									</>
								}
							/>
						))}
					</Route>

					<Route path="/org/:orgId/wks/:workspaceId" element={<WorkspaceRoutes />}>
						<Route
							path=""
							element={
								<>
									<PageTitle title="Dashboard" />
									<Dashboard />
								</>
							}
						/>
						<Route path="dashboard" element={<Navigate to=".." relative="path" replace />} />
						<Route
							path="deployments"
							element={
								<>
									<PageTitle title="Deployments" />
									<Deployments />
								</>
							}
						/>
						<Route
							path="map"
							element={
								<>
									<PageTitle title="Service map" />
									<ServiceMap />
								</>
							}
						/>
						<Route
							path="resources"
							element={
								<>
									<PageTitle title="Resources" />
									<Resources />
								</>
							}
						/>
						<Route path="new" element={<NewResourceRedirect />} />
						<Route
							path="resource/:resourceId"
							element={
								<>
									<ResourceTitle />
									<Resource />
								</>
							}
						/>
						<Route
							path="secrets"
							element={
								<>
									<PageTitle title="Secrets" />
									<Secrets />
								</>
							}
						/>
						<Route
							path="previews"
							element={
								<>
									<PageTitle title="Previews" />
									<Previews />
								</>
							}
						/>
						<Route
							path="webhooks"
							element={
								<>
									<PageTitle title="Webhooks" />
									<Webhooks />
								</>
							}
						/>
						<Route path="observability" element={<Observability />} />
						<Route
							path="settings"
							element={
								<>
									<PageTitle title="Settings" />
									<Settings />
								</>
							}
						/>
						<Route path="*" element={<NoRoute />} />
					</Route>
					<Route path="*" element={<NoRoute />} />
				</Route>
			</Routes>
		</Suspense>
	);
}

function AppProviders() {
	return (
		<NuqsAdapter defaultOptions={NUQS_DEFAULTS}>
			<TransportProvider transport={transport}>
				<QueryClientProvider client={queryClient}>
					<AppLoaderProvider>
						<AuthProvider>
							<ThemeProvider>
								<Toaster />
								<ErrorBoundary>
									<AppRoutes />
								</ErrorBoundary>
							</ThemeProvider>
						</AuthProvider>
					</AppLoaderProvider>
				</QueryClientProvider>
			</TransportProvider>
		</NuqsAdapter>
	);
}

// Before the router reads the address.
keepSharedLayout();
const router = createBrowserRouter([{ path: "*", Component: AppProviders }]);
followRouter(router);

export default function App() {
	return <RouterProvider router={router} />;
}
