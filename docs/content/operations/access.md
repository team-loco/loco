---
title: "Organizations and access"
---

An organization holds workspaces, and a user works in a workspace only after they accept an invitation to its organization and an organization admin grants them that workspace.

## Organization roles

A user holds one or more scopes on an organization:

| Scope | Grants |
| --- | --- |
| `member` | See the organization, its member list and the workspaces the user has been granted. No access to any workspace. |
| `read` | Read every workspace in the organization. |
| `write` | Create workspaces and change every workspace in the organization. |
| `admin` | Administer every workspace in the organization, delete the organization, read its audit log, and invite and remove members. |

`read`, `write` and `admin` each include `member`. The user who creates an organization holds all three.

`OrgService.SetOrgMemberRole` lets an organization admin set an existing member to Admin (`read`, `write`, `admin`) or Member (`member` only). Workspace and resource grants stay unchanged. Demoting or removing an organization admin requires another active admin, even when the target admin is suspended. Otherwise it fails with `FailedPrecondition`; self-demotion follows the same rule. Role changes record an `org_member.role_changed` audit record. `loco org member set-role <email> admin|member` sets a role by email. Organization admins can also change roles from the dashboard’s Team page.

## Invite and remove members

Sessions and API tokens use the same action permissions for organization, invitation, membership, role and account-status operations. Organization creation requires a real human owner, which a personal token can represent. A workspace created by a session or personal token receives the existing human creator grants; the token's stored scope ceiling still limits its access. Organization, workspace and resource tokens create no human grants.

A user joins an organization only by accepting an invitation. An organization admin invites an email address with `loco org invitation create <email>` (`OrgService.InviteOrgMember`), and the user joins the next time they sign in with that verified email address. The invitation carries the role the invitee receives, `member` unless the inviter chooses `admin`; the dashboard's invite drawer offers both. `loco org invitation list` lists pending invitations, `loco org invitation resend <id>` extends one and `loco org invitation revoke <id>` revokes one. An expired invitation stays in the list and can be resent until the API deletes it, [`AUDIT_RETENTION`](../reference/api-environment.md) after it expired.

The dashboard and CLI return a sign-in link for the inviter to copy and share. Core sends no email. Installations that want invitation email consume the [`invitation.created` and `invitation.resent` webhook events](webhooks.md#invitation-events). Resending extends the invitation expiry and records a new event.

`OrgService.RemoveOrgMember` removes a member, naming the user by the ID `UserService.WhoAmI` returns for them. `OrgService.ListOrgMembers` lists each member with their organization scopes, join date and last recorded sign-in. Role changes preserve the join date. Sign-in timestamps update at most once per `LOCO_TOKEN_LAST_USED_INTERVAL`, except when identity email details change; they do not measure session activity. The dashboard Team page displays both dates. `OrgService.ListOrgPeople` lists members and open invitations together, one page at a time, with a search across names and emails and a filter for the members with access to one workspace. `loco org member list` lists the members with role, join date and last sign-in, and `loco org member remove <email>` removes one after a confirmation (`--yes` skips it). Removing a member also removes every workspace and resource grant they hold in that organization.

## Grant a workspace

`WorkspaceService.CreateMember` grants `read`, `write` or `admin` on one workspace, and the dashboard's Team page calls it. It fails with `FailedPrecondition` for a user who is not a member of the workspace's organization; invite them to the organization first.

A member sees the workspaces they hold `read` on, plus every workspace of an organization they hold `read` on. With a user session, `loco use`, `--org` with `--workspace`, and the dashboard's workspace switcher use that set.

`WorkspaceService.CreateMember` accepts one or more unique scopes per request. Valid scopes are `read`, `write` and `admin`.

`WorkspaceService.SetMemberScopes` sets the scopes an existing workspace member holds on the workspace, in one change, and leaves their grants on single resources as they are. It requires `write` on the workspace and every scope it adds; taking a scope away requires `admin`. It fails with `NotFound` for a user who holds no scope on the workspace. A change records a `member.access_changed` audit record with the scopes before and after. `WorkspaceService.DeleteMember` removes the member's workspace scopes and their grants on every resource in the workspace.

## Deploy from CI with an API token

Use a scoped API token to run `loco infra plan`, `loco infra apply` and `loco deploy` from a clean CI runner. Create a token on the dashboard's Tokens page and select **Read** on the target workspace for planning or **Write** for applying and deploying. The dashboard's **Write** level grants both scopes. If you create the token with `loco token create` or the API, specify both `read` and `write` for deployments so the CLI can resolve the workspace and plan before it applies.

Set `LOCO_TOKEN` from your CI secret store. Set `LOCO_HOST` to the HTTPS API URL of the instance that issued the token. Supply the organization name or ID and the workspace ID explicitly:

```sh
export LOCO_HOST=https://api.loco.build
export LOCO_ORG=my-org
export LOCO_WORKSPACE=0199b6c4-5d1e-7f00-8000-000000000001
export LOCO_ENV=production

loco infra plan
loco deploy --yes
```

Use `--org` and `--workspace` to override the corresponding environment variables, and `--env` to choose an environment by name or ID. A `--host` flag must match `LOCO_HOST` so a token cannot follow a host override. A set `LOCO_TOKEN` takes precedence over saved credentials. An empty value fails. Unset the variable to use the local session. If the API rejects an expired or revoked token, replace the CI secret with a valid token and rerun the command.

`TokenService.CreateToken` requires a signed-in session. A request made with a personal or owned API token gets `PermissionDenied`, and `loco token create` asks you to unset `LOCO_TOKEN` and run `loco login`. Personal tokens belong to the caller's user account and require `user:write` on that account. Organization, workspace and resource tokens require `admin` on their owner. Every requested scope must fit both the caller's current permissions and the owner's hierarchy.

An entity scope combines the entity type, entity ID and permission. Token creation accepts one or more unique entity scopes per request. Revoking an owned token requires admin access on its owner; a signed-in user can revoke their own personal tokens.

## Token identity and access

A personal API token acts as its user. Its effective permissions are the intersection of its stored scopes and the user's current grants, including inherited organization and workspace permissions. Removing a grant removes that token access. Suspending the user stops authentication; deleting the user deletes their personal tokens.

Organization, workspace and resource tokens act as themselves. Their issuing user's later permissions or suspension do not change their stored access, and removing the issuing user does not revoke them. The owning entity's administrators manage these tokens. Deleting the owning entity revokes its tokens. Token issuance records the issuer for attribution without creating a user account or user grants for the token.

API-token activity records the token as actor. Deleting a user clears their creator reference on organizations and API tokens. Historical workspace, environment, resource and invitation references can remain; they confer no access. An unresolved invitation issuer displays **Unavailable inviter** and the invitation can still be claimed under the organization's normal rules.

## Find users

`UserService.ListUsers` requires system read. `query` keeps the users whose name or email contains the text, ignoring case, and `include_total_count` sets `total_count` to the number of matches (exact up to 10,000). `locoadm user list [--query TEXT]` prints each user's name, email, state and last active time.

Callers holding system read also see each user's `status` (`active` or `suspended`) and `last_active_at` on `ListUsers` and `GetUser`. `last_active_at` is the last recorded session activity: the latest use of any of the user's sessions. Sessions end when their refresh token expires, so a user with no session has none; `locoadm user list` shows `—` for it.

## Manage another user's account

A system admin manages another user's sessions and account. A system reader can look but not change anything; any other caller gets `PermissionDenied`.

| Call | On another user's account |
| --- | --- |
| `UserService.ListSessions` | Lists the user's sessions. Requires system read. |
| `UserService.RevokeSession` | Ends one of the user's sessions. Requires system admin. |
| `UserService.RevokeUserSessions` | Ends every session of the user. Requires system admin. |
| `UserService.GetAccountDeletionImpact` | Previews deleting the account. Requires system read. |
| `UserService.DeleteUser` | Deletes the account. Requires system admin. |
| `UserService.SetUserStatus` | Suspends or reinstates the user. Requires system admin. |

`ListSessions`, `RevokeSession` and `GetAccountDeletionImpact` take an optional `user_id`; without it they act on the caller's own account and need a session sign-in. `RevokeUserSessions` and `DeleteUser` always name the user. `OrgService.ListUserOrgs` with another user's `user_id` requires system read and returns each organization with the user's `scopes` on it.

`SetUserStatus` accepts a user ID or email and must target another user. Requests to suspend or reinstate the caller return `PermissionDenied`.

## Personal preferences

`UserService.GetPreferences` and `UserService.UpdatePreferences` read and change the signed-in person's own settings: theme, clock and log display for the account, pinned queries per workspace and the dashboard layout per environment. They need a session sign-in; API tokens get `PermissionDenied`. Naming a workspace needs read on it or on one of its resources, and naming an environment needs read on its workspace. A setting the person never changed comes back with its default. An update changes only the settings it carries.

## Service map arrangement

Each environment has one service map arrangement that everyone who can open the environment sees: where resources and the Internet box are placed, and which icon a service has. Changing it needs write on the workspace, and it is the same for the dashboard and API tokens.

| Call | What it does |
| --- | --- |
| `EnvironmentService.ListServiceMapBoxes` | Returns the saved places and icons of the resources the caller can read, and the Internet box's saved place in `internet`. |
| `EnvironmentService.SaveServiceMapBoxes` | Saves the places and icons it names, up to 500 resources a call, and the Internet box's place when `internet` is set. The rest of the arrangement stays as it is. A resource listed in `unplaced_ids` takes the place sent only if it has none saved, and so does the Internet box when `internet_unplaced` is true. |
| `EnvironmentService.ClearServiceMapPositions` | Removes every saved place in the environment, the Internet box's included. Icons stay. |

The first time someone moves a box on the dashboard and saves, the places of all the other boxes on the map are saved with it, and adding a resource or making a service public later moves none of them. A resource added later goes to its automatic place, or the nearest free one. Saving only an icon saves no places.

The Internet box is on the traffic map while the environment has a public service. Its saved place stays when the last public service becomes private, and is used again when a service becomes public. If a resource was placed there meanwhile, the Internet box is drawn at the nearest free place.

## Delete an account

`UserService.DeleteUser` requires `user:admin` on the target account, using a session or API token. It removes the account's organization, workspace and resource grants, sign-in identities, preferences, CLI sessions and personal API tokens in one transaction. The user does not need to leave each organization first.

Settings → Personal checks the account's deletion impact before confirmation. It lists organizations that need another active administrator and pages through active organization, workspace and resource tokens the user issued. Token details appear only while the user can read the owner; only an owner administrator can revoke them. A generic notice covers tokens belonging to owners the user can no longer access. Surviving tokens do not block deletion: arrange a handover or revoke unused tokens before continuing.

`UserService.GetAccountDeletionImpact` provides the same preview for the caller's real user account with `user:read`. Personal API tokens can request it, with owner visibility and revocation controls bounded by their stored scopes and current user grants. A preview does not reserve permission or guarantee deletion; the final delete checks current administration again.

Deletion fails with `FailedPrecondition` naming any organization the target administers without another active human administrator, even when the target is suspended. Promote another active member to administrator or delete that organization first. Having created an organization, workspace or environment does not otherwise block account deletion.

Shared resources and organization-owned tokens stay with their owning entities. Historical creator and issuer IDs confer no access. A pending CLI or device-login approval cannot create a session after its account is deleted or suspended, and a suspended account cannot refresh a CLI session.

## Open streams and access changes

Log tails and deployment watches recheck their original credential and the requested permissions while open, including while idle. Deleting or suspending a user, revoking or expiring a credential, or removing the required permission ends the affected stream. Organization, workspace and resource token streams do not depend on the issuer's account after issuance.

The API reads `LOCO_STREAM_AUTH_INTERVAL` (default `5s`) and `LOCO_STREAM_AUTH_TIMEOUT` (default `2s`) at startup. Both must be positive durations, and the timeout must not exceed the interval; the API refuses to start otherwise. Access changes stop new delivery within one recheck interval plus the validation timeout, normally at most seven seconds with the defaults. A blocked HTTP write gets one additional validation timeout to finish before the transport aborts it. A failed database check also ends the stream. Responses already in flight or buffered by the client may still arrive. Already accepted deployments and builds continue under their normal lifecycle.

## API token lifetime

The API limits token lifetimes with `LOCO_API_TOKEN_MAX_LIFETIME`, a Go duration of at least one second, defaulting to `8760h` (365 days). `ConfigService.GetConfig` exposes the limit as `api_token_max_lifetime_seconds`. The dashboard offers expiry choices up to that limit. The dashboard and `loco token create` default to 30 days, capped at the server maximum when it is shorter. The CLI rejects explicit `--expires` durations outside the permitted range. Use `--expires 7d` to request a shorter lifetime.

An expired token stops authenticating and stops counting toward `LOCO_LIMIT_TOKENS_PER_ENTITY`. It stays listed, marked expired, for the organization's expired-token retention limit, `LOCO_LIMIT_EXPIRED_TOKEN_RETENTION_DAYS` (30 days), and the API then deletes it. Personal tokens keep the install default. Creating a token with the name of an expired one replaces it. A system admin can change an organization's retention with `OrgService.SetOrgLimits` (`expired_token_retention_days`), and the dashboard shows it under **Settings > Limits**.

## Suspend an organization

An installation's operator can stop everything an organization runs without deleting any of it, for abuse, non-payment or a legal hold. `OrgService.SuspendOrg` takes the organization ID and a reason, and `OrgService.ResumeOrg` lifts the suspension. Both require `system:admin`; organization admins cannot call them.

```sh
curl -sS "$LOCO_API/loco.admin.v1.OrgAdminService/SuspendOrg" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"orgId":"<org-id>","reason":"Unpaid invoice"}'
```

While an organization is suspended:

- Every service and job of its workspaces is removed from its cluster, so none of its pods run. Services, specs, secrets, domains and deployment history stay as they are.
- Its buckets stay on their clusters with every object. Reads, lists, deletes and existing links to objects keep working; uploads fail, in the dashboard and CLI with the reason and in S3 clients with `AccessDenied`. Expiry rules delete nothing until the organization is resumed, and then delete what came due meanwhile.
- Its [volumes](volumes.md) keep their files.
- Its queued and running builds are canceled.
- Deployments, applies that deploy, scaling and new builds fail with `FailedPrecondition` and the reason, so `loco deploy` fails too.
- Reads, secret and domain changes, deletes and member changes keep working.
- The dashboard shows the reason in a banner on the organization's pages, and `OrgService.GetOrg` returns it in `suspended_at` and `suspension_reason`.

`ResumeOrg` sends each active deployment's application back to its cluster, including secret and domain changes made during the suspension. Both calls are idempotent: suspending a suspended organization keeps the first reason and records nothing, and resuming an active one changes nothing. Each change records an `org.suspended` or `org.resumed` audit record, which the organization's audit log lists and install webhooks can subscribe to.

## Count limits

The API caps how many of each thing can exist, so one account cannot fill the control plane. A create past a cap fails with `ResourceExhausted` and a message that names the count, the limit and the variable that raises it, such as `the workspace has 100 of 100 resources; delete one or ask a Loco administrator to raise LOCO_LIMIT_RESOURCES_PER_WORKSPACE`. `loco` prints that message and exits non-zero, and a `loco infra apply` or `loco deploy` that would create services or domains past a cap changes nothing. Lowering a limit deletes nothing; it only refuses new creates. `loco org limits` shows the current organization's limits and marks the ones an administrator overrode for it.

| Limit | Counted per | Default | API variable |
| --- | --- | --- | --- |
| Organizations | user who created them | 10 | `LOCO_LIMIT_ORGS_PER_USER` |
| Workspaces | organization | 100 | `LOCO_LIMIT_WORKSPACES_PER_ORG` |
| Members | organization | 500 | `LOCO_LIMIT_MEMBERS_PER_ORG` |
| Open invitations | organization | 100 | `LOCO_LIMIT_INVITATIONS_PER_ORG` |
| Environments | workspace, preview environments aside | 10 | `LOCO_LIMIT_ENVIRONMENTS_PER_WORKSPACE` |
| Preview environments | workspace | 5 | `LOCO_LIMIT_PREVIEWS_PER_WORKSPACE` |
| Resources | workspace | 100 | `LOCO_LIMIT_RESOURCES_PER_WORKSPACE` |
| Webhooks | workspace | 20 | `LOCO_LIMIT_WEBHOOKS_PER_WORKSPACE` |
| API tokens | user, organization, workspace or resource that owns them | 50 | `LOCO_LIMIT_TOKENS_PER_ENTITY` |
| Secrets | environment | 256 | `LOCO_LIMIT_SECRETS_PER_ENVIRONMENT` |
| Builds running at once | organization, across its workspaces | 5 | `LOCO_LIMIT_CONCURRENT_BUILDS_PER_ORG` |
| Services | `loco.yaml` file in one plan or apply | 100 | `LOCO_LIMIT_SERVICES_PER_FILE` |
| Bucket storage, in GiB | organization, every bucket together | 1024 | `LOCO_LIMIT_BUCKET_STORAGE_GIB` |
| Volume storage, in GiB | organization, the size of every volume together | 1024 | `LOCO_LIMIT_VOLUME_STORAGE_GIB` |
| Largest volume, in GiB | volume, its size | 1024 | `LOCO_LIMIT_MAX_VOLUME_SIZE_GIB` |

Bucket storage refuses no create: once every bucket of an organization together stores its limit or more, they all pause their uploads until the organization is back under; see [organization bucket storage](buckets.md#organization-bucket-storage). Volume storage counts the size of each [volume](volumes.md), not the files on it, and refuses to create or grow a volume past the limit. The largest volume is the size one volume may be created with or grow to; a volume that is larger when the limit is lowered keeps its size, but it cannot grow, and restoring its backup or copying it to another environment needs a limit of at least its size.

A build past the concurrent build limit is not refused. It stays queued and starts by itself within a few seconds, oldest first, once another build of the organization ends or an administrator raises the limit. A build counts from the moment it is sent to a build cluster. The time it waits does not count toward its time limit. The build's message says what it waits for, in the dashboard, in `loco build get` and in the output of `loco deploy`. Lowering the limit stops no build that has started. Builds on a cluster that is removed or that Loco has lost contact with do not count, so an organization runs more than its limit when such a cluster comes back, until those builds end.

An invitation is refused while the organization is at its member or open-invitation limit. A user signing in with an open invitation to an organization at its member limit signs in without joining it, and the invitation stays open until it expires.

The number of deployments and builds kept is not capped; the API deletes the oldest instead. Creating a deployment deletes the resource's deployments in that environment past the newest `LOCO_LIMIT_DEPLOYMENT_HISTORY` (100), except active and unfinished deployments, those a cluster still runs, and for a day after it was created, a deployment whose request carried an idempotency key. Creating a build deletes the resource's builds past the newest `LOCO_LIMIT_BUILD_HISTORY` (100) once the image and source sweepers have deleted their image and source; with `LOCO_IMAGE_RETENTION=0` succeeded builds are kept. Their events stay until `EVENTS_RETENTION` removes them; each pruning is an audit record with principal `system`. Pruning never deletes audit records, and neither does deleting a user, API token, workspace or organization; audit records are deleted only by `AUDIT_RETENTION`, which keeps every record a build, deployment, secret or job pause still names.

Logs, traces and metrics expire after `LOCO_LIMIT_LOG_RETENTION_DAYS`, `LOCO_LIMIT_TRACE_RETENTION_DAYS` and `LOCO_LIMIT_METRIC_RETENTION_DAYS` days (365 each), the organization's retention limits. A caller with workspace write can keep each signal for fewer days with `WorkspaceService.UpdateWorkspace`: `log_retention_days`, `trace_retention_days` and `metric_retention_days` take 1 to the organization's limit, `0` clears the workspace's value, and any other value fails with `InvalidArgument` naming the limit. A workspace without its own value keeps the limit. A workspace keeps each signal for the smaller of its own value and the organization's limit, so lowering a limit caps every workspace above it and raising it again restores their own values. Each change records a `workspace.updated` event with the old and new values. `GetWorkspace` and the workspace lists return each workspace's own values in `retention` and the days that apply in `effective_retention`. `loco workspace update` sets them with `--log-retention-days`, `--trace-retention-days` and `--metric-retention-days`, sends only the flags given, and prints each signal's own and applied days:

```sh
loco workspace update my-workspace --log-retention-days 7 --trace-retention-days 14
loco workspace update my-workspace --log-retention-days 0
```

The observability proxy writes the workspace's retention into each row it ingests, so a change applies to rows ingested after the proxy's retention cache next refreshes, at most `INGEST_RETENTION_CACHE_TTL` (30 seconds) later, and existing rows keep the retention they were written with. Records that name no workspace, such as Kubernetes events and Envoy's own metrics, keep the install defaults.

A logs, traces or metrics query, or a log tail with a start time, reads from its start or from the oldest time the workspace's effective retention for that signal still covers, whichever is later. A query that ends before that time returns no results. Queries of the installation scope use the system tenant's retention, `LOCO_SYSTEM_RETENTION_DAYS`. The dashboard offers only time ranges within the retention.

Deleting a resource, a workspace or an organization also deletes its logs, traces and metrics. The delete queues one purge in the same transaction, which runs `LOCO_TELEMETRY_PURGE_DELAY` (5 minutes) later. The proxy refuses every record of a deleted resource or workspace once it refreshes its cached placements, at most `INGEST_PLACEMENT_CACHE_TTL` (30 seconds) plus its 5-second control-plane call after the delete, so records a worker cluster that keeps running a deleted resource sends after that, for example while it is offline from the control plane, are never stored. While the proxy cannot reach the API it uses its cached placements for up to an hour, so records a deleted resource sends in that time are stored, and those written after the purge stay until their retention ends. The delay lets the records the proxy admitted before it learned of the delete reach ClickHouse first, including asynchronous inserts that ClickHouse flushes after the proxy's write has timed out. The purge asks the observability proxy to delete the scope's rows, and ClickHouse removes them in the background, so they can stay readable for a short time after the purge runs. A failed purge is retried with backoff. An installation without `LOCO_OBS_PROXY_URL` queues no purges and keeps the telemetry until it expires.

`ConfigService.GetConfig` reports the install defaults in `count_limits`. A system admin can override every limit except organizations per user and services per file for one organization, for example to give a large customer more workspaces. Per-workspace and per-resource overrides apply to every workspace or resource of the organization. Each change needs a reason of 1 to 500 characters and records an `org.limits_changed` event with the reason and the old and new values:

```sh
locoadm org limits set <org-id> --workspaces-per-org 500 --reason "Enterprise contract"
locoadm org limits unset <org-id> workspaces-per-org --reason "Contract ended"
locoadm org limits get <org-id>
```

`OrgService.GetOrgLimits` returns an organization's effective limits, the ones it overrides and the latest reason to any member. A caller whose only scopes are on the organization's workspaces or resources reads the effective limits alone. The dashboard shows the usage beside each create button, such as "42 of 100 workspaces". `OrgService.SetOrgLimits` takes the limits, an `update_mask` naming the ones to change, where 0 returns a limit to the install default, and the reason; it requires `system:admin`. System readers and admins find an organization under **Organizations** in the dashboard's System area, which shows its limits and members; admins override a limit or return it to the default there, each with a reason, and suspend or resume the organization.
