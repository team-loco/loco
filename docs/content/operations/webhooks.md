---
title: "Webhooks"
---

Install webhooks deliver events from the entire installation to operator-configured HTTP(S) consumers. System admins manage them under **System → Webhooks**, or through `WebhookService` with `installation: true` and no `workspaceId`. Every installation-webhook call, including reads, requires `system:admin`.

Choose **New webhook**, enter an optional name and receiver URL, then select **All events** or **Choose events**. The API generates the signing secret and shows it once. Copy it to your receiver before closing the dialog. A Slack or Discord webhook URL receives chat messages; see [Slack and Discord](#slack-and-discord).

```sh
curl -sS "$LOCO_API/loco.webhook.v1.WebhookService/CreateWebhook" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"installation":true,"name":"Installation alerts","url":"https://notifications.example.com/events","eventTypes":["alert.firing","alert.resolved"]}'
```

The response contains `webhook` and `secret`. A signing secret is `whsec_` followed by standard base64 encoding of 32 random bytes. PostgreSQL stores the secret encrypted with a per-webhook data key, wrapped by the configured [secrets key provider](secrets-key-provider.md). Lists and delivery history never return it. Configuration and secrets persist across API restarts.

Installation webhooks support the same editing, deletion, test events, delivery history, redelivery and secret rotation described below. Set `installation: true` instead of `workspaceId` on each request. Installation receivers may use HTTP or private addresses; workspace receivers follow the network restrictions below. Two installation webhooks cannot use the same URL.

Events enter the webhook outbox in the transaction that changes platform state, and the same transaction queues a River job for each delivery. API replicas send the deliveries asynchronously, up to 10 at a time each, and retry failures according to `WEBHOOK_RETRY_DELAYS`; `WEBHOOK_TIMEOUT` bounds each attempt. An invitation RPC does not wait for the consumer. Consumers must handle repeated deliveries. The API deletes a delivery's history 30 days after it was created, independent of `EVENTS_RETENTION` and `AUDIT_RETENTION`.

Requests carry `Webhook-Id`, `Webhook-Timestamp`, and `Webhook-Signature`. Verify the HMAC-SHA256 signature over `Webhook-Id + "." + Webhook-Timestamp + "." + raw request body` using the decoded signing key. The signature header contains `v1,` followed by the base64 signature; secret rotation can produce multiple space-separated signatures. Accept a valid signature and reject stale timestamps before processing the event.

## Workspace webhooks

A workspace webhook delivers the events of one workspace to an HTTPS endpoint. Workspace admins create and manage them on the workspace's **Webhooks** page or through `WebhookService`; every workspace-webhook call requires `workspace:admin`. Deliveries use the outbox, retries, headers and signatures described above.

### Create a webhook

On the **Webhooks** page, choose **New webhook**, enter an optional name and the endpoint URL, and pick **All events** or **Choose events**. Saving shows the signing secret once; copy it before closing the dialog. `WebhookService.CreateWebhook` does the same and returns the secret in `secret`:

```sh
curl -sS "$LOCO_API/loco.webhook.v1.WebhookService/CreateWebhook" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"workspaceId":"<workspace-id>","name":"Deploy alerts","url":"https://hooks.example.com/loco","eventTypes":["build.failed"]}'
```

| Field | Value |
| --- | --- |
| `workspace_id` | Workspace that owns the webhook |
| `url` | Endpoint, at most 2048 characters: `https` with a host name and no user info. With `WEBHOOK_ALLOW_PRIVATE_NETWORKS` on the API, `http` and private addresses are accepted too |
| `event_types` | Event types and audit actions to deliver, at most 100; an empty list delivers every record |
| `name` | Optional label of at most 100 characters, shown in the webhook list |

`UpdateWebhook` replaces a webhook's name, URL and event types, and pending retries go to the new URL. `DeleteWebhook` removes the webhook and its deliveries. The row's menu on the **Webhooks** page offers both as **Edit** and **Delete**.

A workspace holds at most 20 webhooks, the API's `LOCO_LIMIT_WEBHOOKS_PER_WORKSPACE`. A create past the limit fails with `ResourceExhausted`. A system admin can raise or lower it for one organization with `OrgService.SetOrgLimits` (`webhooks_per_workspace`); see [count limits](access.md#count-limits).

### Manage webhooks with the CLI

`loco webhook` covers the same calls for the current workspace, with `--org` and `--workspace` to pick another:

```sh
loco webhook create https://hooks.example.com/loco --name "Deploy alerts" --events build.failed
loco webhook list
loco webhook update <id> --url https://hooks.example.com/new   # only the flags given change
loco webhook rotate-secret <id> --grace-period 1h
loco webhook deliveries <id> --status failed
loco webhook redeliver <delivery-id> --webhook <id>
loco webhook delete <id> --yes
```

`create` and `rotate-secret` print the signing secret once; no other command shows it. `--events=` on `update` delivers every event. `-o json` prints the API response.

### Record types

A webhook receives two kinds of record: operational events, which report what the platform observed, and audit actions, which record who changed what. `event_types` names records of either kind. An empty list delivers every record recorded in the workspace. Loco never gives an audit action the name of an event type, so a name selects one kind. `CreateWebhook` and `UpdateWebhook` reject any name that is in neither table with `InvalidArgument`.

Operational events:

| Group | Event types |
| --- | --- |
| Resources | `resource.degraded`, `resource.recovered`, `resource.partial_transferred`, `resource.deleted` |
| Deployments | `deployment.created`, `deployment.ready`, `deployment.failed`, `deployment.canceled` |
| Builds | `build.created`, `build.started`, `build.succeeded`, `build.failed`, `build.canceled` |
| Clusters | `cluster.silent`, `cluster.recovered`, `cluster.health_changed` |
| Jobs | `job.run.failed`, `job.run.missed` |
| Installation alerts | `alert.firing`, `alert.resolved`; install webhooks only, see [installation alerts](alerts.md) |

Audit actions:

| Group | Audit actions |
| --- | --- |
| Users and sessions | `user.created`, `user.updated`, `user.deleted`, `user.suspended`, `user.reinstated`, `session.revoked`, `user_sessions.revoked`, `cli_login.approved`, `cli_login.completed` |
| System roles | `system_role.claimed`, `system_role.granted`, `system_role.revoked`, `system_elevation.started`, `system_elevation.ended` |
| Organizations | `org.created`, `org.updated`, `org.deleted`, `org.suspended`, `org.resumed`, `org.limits_changed`, `org.operator_accessed`, `org_member.added`, `org_member.role_changed`, `org_member.removed` |
| Invitations | `invitation.created`, `invitation.resent`, `invitation.claimed`, `invitation.revoked` |
| Workspaces | `workspace.created`, `workspace.updated`, `workspace.deleted`, `member.added`, `member.access_changed`, `member.removed` |
| Environments | `environment.created`, `environment.updated`, `environment.deleted` |
| Resources | `resource.created`, `resource.updated`, `resource.delete_requested`, `resource.scaled`, `resource.restarted`, `resource.transferred`, `resource.run_triggered`, `resource.paused`, `resource.resumed`, `resource.keys_rotated`, `resource.keys_revealed` |
| Volumes | `volume.delete_scheduled`, `volume.restored`, `volume.deleted`, `volume.backup_triggered` |
| Job runs | `job_run.cancel_requested` |
| Bucket objects | `bucket_object.uploaded`, `bucket_object.deleted`, `bucket_object.link_created` |
| Domains | `domain.created`, `domain.updated`, `domain.deleted` |
| Secrets | `secret.set`, `secret.deleted`, `secret_key.rewrapped` |
| Tokens | `token.created`, `token.revoked` |
| Webhooks | `webhook.created`, `webhook.updated`, `webhook.deleted`, `webhook.secret_rotated`, `webhook.test`, `webhook_delivery.redelivered` |
| Builds and deployments | `build.requested`, `build.start_requested`, `build.cancel_requested`, `deployment.requested`, `deployment.cancel_requested`, `deployment.deleted` |
| Clusters | `cluster.registered`, `cluster.created`, `cluster.join_token_issued`, `cluster.paused`, `cluster.resumed`, `cluster.removed`, `cluster.restored` |
| Loco itself | `build_image.deleted`, `build_history.pruned`, `deployment_history.pruned`, `job_run_history.pruned` |

The **Choose events** list on the **Webhooks** page offers the types the dashboard shows.

**Send test event** on a webhook's row, or `SendTestEvent`, records a `webhook.test` audit action and delivers it to that webhook only, whatever event types it subscribes to.

### Rotate the signing secret

Choose **Rotate signing secret** in the webhook's menu and pick how long the old secret keeps working: **None**, **1 hour**, **24 hours** or **7 days**. The dialog shows the new secret once. `RotateWebhookSecret` takes the same choice as `grace_period_seconds`, from `0` to `604800`, and returns the new secret in `secret`.

During the grace period `Webhook-Signature` carries one signature per secret. The webhook's `previous_secret_expires_at` and the **Signing** row of its detail panel show when the old secret stops. With `0` the old secret stops at once. Rotating again during a grace period drops the older of the two secrets.

### Deliveries and redelivery

Select a webhook on the **Webhooks** page to open its deliveries, newest first, and switch between **All** and **Failing**. A delivery succeeds when the endpoint answers with a 2xx status. A 4xx response other than 408 (request timeout) or 429 (rate limit) ends the delivery as **Failed** immediately. Other failures are **Retrying** while attempts remain in `WEBHOOK_RETRY_DELAYS` (by default 30 seconds, 2 minutes, 10 minutes, 1 hour, 6 hours and 24 hours apart), and **Failed** after the last one; each failing delivery shows its last error and attempt count.

The **Redeliver** button on a delivered or failed delivery sends it again with the same `Webhook-Id` and restarts its retry schedule. Through the API, `ListWebhookDeliveries` lists deliveries with an optional `status` (`pending`, `succeeded` or `failed`) and `failing` filter. Each delivery carries `last_status_code`, the HTTP status the endpoint answered its last attempt with, or 0 when that attempt got no response; `loco webhook deliveries` shows it in the `HTTP` column. `RedeliverWebhookDelivery` takes the delivery ID. Redelivering a pending delivery fails with `FailedPrecondition`.

### Verify a signature

Any [Standard Webhooks](https://www.standardwebhooks.com/) library verifies Loco deliveries. Without one, this Go function checks a request against the webhook's signing secret and rejects timestamps more than five minutes off:

```go
func verify(secret string, h http.Header, body []byte) bool {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return false
	}
	ts, err := strconv.ParseInt(h.Get("Webhook-Timestamp"), 10, 64)
	if err != nil || time.Since(time.Unix(ts, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.%d.", h.Get("Webhook-Id"), ts)
	mac.Write(body)
	want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	for _, sig := range strings.Fields(h.Get("Webhook-Signature")) {
		if hmac.Equal([]byte(sig), []byte(want)) {
			return true
		}
	}
	return false
}
```

## Slack and Discord

Paste a Slack or Discord incoming-webhook URL as the receiver URL, and Loco posts each record as a chat message instead of the signed JSON event. The URL picks the format; there is no setting. The webhook's detail panel shows it under **Format**, and the API returns it in `format`:

| URL | `format` | Message |
| --- | --- | --- |
| `https://hooks.slack.com/services/...` or `https://hooks.slack-gov.com/services/...` | `WEBHOOK_FORMAT_SLACK` | Slack `text` in mrkdwn |
| `https://discord.com/api/webhooks/<id>/<token>`, also `discordapp.com`, `ptb.discord.com` and `canary.discord.com` | `WEBHOOK_FORMAT_DISCORD` | One Discord embed, coloured by severity |
| A Discord webhook URL ending in `/slack` | `WEBHOOK_FORMAT_SLACK` | Slack `text`, which Discord's Slack-compatible endpoint accepts |
| Any other URL | `WEBHOOK_FORMAT_GENERIC` | The signed JSON event |

A message names the event as the dashboard's Events view does, then the resource, region and environment, the event's message and reason, who requested it, and a link to the resource's page. A record without a resource, or about a deleted one, links to its cluster or workspace. Audit actions show their action name, and `webhook.test` shows **Test event**. Links need the API's `WEB_URL` set to an absolute `http` or `https` URL; otherwise messages carry no link. Errors are red and warnings amber; Slack messages start with 🔴 or ⚠️. Long values are shortened to fit Discord's embed limits.

A failed deploy posts this to Slack:

```json
{"text": "🔴 *Deploy failed: web in us-ca-1 (production)*\nThe new version did not become healthy within its deploy timeout, so Loco stopped it. Check its replicas and logs, then redeploy.\nReason: `deploy_timeout`\nBy Ada Owner\n<https://loco.example.com/org/.../resource/...?env=...|Open in Loco>"}
```

and this to Discord:

```json
{"embeds": [{"title": "Deploy failed: web in us-ca-1 (production)", "description": "The new version did not become healthy within its deploy timeout, so Loco stopped it. Check its replicas and logs, then redeploy.", "url": "https://loco.example.com/org/.../resource/...?env=...", "color": 15026253, "timestamp": "2026-01-02T03:04:05Z", "fields": [{"name": "Reason", "value": "`deploy_timeout`", "inline": true}], "footer": {"text": "By Ada Owner"}}]}
```

`api/service/testdata/webhook-payloads` holds the Slack and Discord message of each recorded example beside its JSON event. Requests still carry the signing headers, which Slack and Discord ignore, and retries, timeouts and delivery history work as for any receiver. Slack and Discord answer a removed webhook or archived channel with a 4xx status, which fails the delivery at once like any other 4xx; their 429 rate-limit answers are retried on the `WEBHOOK_RETRY_DELAYS` schedule, ignoring `Retry-After`. Only the URL picks the format: other Slack-compatible receivers, such as Mattermost, get the signed JSON event.

## Invitation events

Core sends no email. A deployment that wants invitation email consumes `invitation.created` and `invitation.resent` and renders the email itself. Both events carry the same `data` fields:

| Field | Value |
| --- | --- |
| `email` | Invitee's normalized email address |
| `org_name` | Organization name |
| `inviter_name` | Original inviter's name, or an empty string when unset |
| `inviter_email` | Original inviter's email address |
| `expires_at` | Invitation expiry in UTC, formatted as RFC3339 |
| `link` | Sign-in URL: `WEB_URL` plus `/login?login_hint=` and the URL-encoded invitee email |

The enclosing event includes `orgId`, `subject.type` (`invitation`), and `subject.id` (the invitation ID). Its `actor` identifies the user who performed the action, with the `name` and `email` its audit record holds; a resend can have a different actor from the original inviter.

`invitation.created` records a new invitation. `invitation.resent` extends an open invitation's expiry, including an expired invitation that has not been revoked or claimed, and records the renewed expiry. Both changes and their events commit together. Claimed or revoked invitations cannot be resent. Invitation responses always include the link to copy; webhook delivery results do not change an invitation.

## Failure events

`deployment.failed` records a deployment entering the failed status, which happens once a region of it fails. Its `reason` says why: `build_failed` when its build failed, `apply_failed` when Loco could not apply it to the cluster, `image_pull_failed` when the image cannot start, `config_error` when the configuration keeps it from starting, such as a missing secret, or when the image it built keeps files in a folder inside the service's volume, `restarts_exhausted` when Loco stopped the version because a replica restarted more often than its failure policy allows, and `deploy_timeout` when it was not healthy within its deploy timeout. It carries `restarts`, the replica's restarts since it last stayed up for the health window, when Loco stopped the version for restarts. A running version that keeps running while its replica restarts records `resource.degraded` with the replica's problem as its `reason`, and `resource.recovered` once the replica stays up for the health window. `build.failed` records a failed build. Their `producer` is the component that reported it, and their `initiator` is whoever requested the deployment or build: `type` is `user` with the user's `id`, `name` and `email`, or `api_token` with the token's `id` and `name`. The name and email are those the request's audit record holds, so renaming or deleting the user leaves them unchanged. Every event about a build or deployment carries `initiator`, `build.succeeded` included. Both carry these `data` fields:

| Field | Value |
| --- | --- |
| `resourceId` | Resource ID |
| `resource_name` | Resource name |
| `buildId` | Build ID; on `deployment.failed`, only when the deployment runs a build |

The failure message and its machine-readable cause sit on the event itself, beside `data`: `message` is the failure message and `reason` the cause. A `build.failed` event's `reason` is `source_upload_expired` when the source was not uploaded before its upload URL expired, `source_download_failed` when the API could not download a GitHub build's commit, `push_refused` when the API refused to build and deploy a push, otherwise `build_failed`.

`deployment.failed` also carries `deploymentId`, `environmentId` and `regions` in `data`, the regions that failed. `deployment.ready` carries the same fields, with every region the deployment runs in, and `deployment.created` carries `regions`, the regions it targets.

## Cancellation events

`deployment.canceled` records a deployment that ended `canceled`, once. Its `subject.id` is the deployment ID and `data.deploymentId` repeats it. When a user or API token canceled it, the `deployment.cancel_requested` audit record names that caller, `data.regionsReverted` and `data.regionsKept` list the regions that went back to the previous deployment and the regions that kept this one, and `data.rollbackDeploymentIds` lists the rollback deployments queued for the kept regions. When a newer deployment replaced it, that audit record's principal is `system` and `data.supersededBy` is the newer deployment's ID.

## Job events

`job.run.failed` records a job's run that ended failed or timed out, once per run. Its `subject.type` is `job_run` with the run ID as `subject.id`, its `reason` is `failed` or `timed_out`, and its `producer` is the agent of the cluster that ran it. `job.run.missed` records scheduled times in one region that started no run, once for each reason in a report from the cluster, covering the times that report adds; its `subject` is the resource and its `reason` is `cluster_down`, `still_running`, `backlog` or `schedule_changed`. A paused job records none. It covers only the missed times a report adds, so after an outage longer than the job run history limit it reports only the newest ones.

| Event | Extra `data` fields |
| --- | --- |
| `job.run.failed` | `runId`, `region`, `outcome`, `scheduledAt`, `message` |
| `job.run.missed` | `region`, `from` and `to` (the first and last missed time the report adds, RFC3339), `count` |

## Organization suspension

`org.suspended` records a suspended organization. Its `subject.id` is the organization ID, `data.name` its name and `data.reason` the reason the system admin gave.

## User deletion

`user.deleted` records a deleted Loco user. Its `subject.id` is the user ID, and its `data.identity` is the sign-in identity removed with the user, with the `issuer` and `subject` that the identity provider put in its tokens. Loco erases that identity when the user is deleted, so a consumer that removes the matching account at an identity provider takes it from this object. A retried delivery carries the same object.

## Cluster events

Cluster events belong to the installation, not to an organization, so install webhooks receive them and workspace webhooks do not. Each names the cluster in `name` and `region`, and has `subject.type` `cluster` with the cluster ID as `subject.id`. A paused or removed cluster records no `cluster.silent`; a paused cluster's heartbeats still record the other two.

| Event | Recorded when | Extra `data` fields |
| --- | --- | --- |
| `cluster.silent` | A cluster's agent has not reported for three heartbeat intervals (`LOCO_AGENT_HEARTBEAT_INTERVAL`, 30 seconds by default) since its last heartbeat, or since it enrolled when it has sent none, the point at which the API stops placing work there | none |
| `cluster.recovered` | A silent cluster's agent reports again | `silentSeconds`, the time from the last heartbeat before the silence, or from enrollment when there was none, to the heartbeat that ended it |
| `cluster.health_changed` | The agent reports a different health than its previous heartbeat: `healthy`, `degraded` or `unhealthy` | `old`, `new` |

Each transition records one event, whatever the number of API replicas or restarts. A cluster's first heartbeat records no `cluster.health_changed`.

## Example payloads

`api/service/testdata/webhook-payloads` in the repository holds one install webhook delivery of each of `build.failed`, `deployment.failed`, `cluster.silent`, `cluster.recovered`, `cluster.health_changed`, `invitation.created`, `invitation.resent`, `invitation.revoked`, `user.deleted` and `org.suspended`, plus a `build.failed` for an expired upload, a `deployment.failed` that an API token requested and a `deployment.failed` for a version stopped for restarts. The API's webhook writer renders them, with numbered IDs and a fixed time, from events the API's own code records. A test fails when that output stops matching the files, so a consumer can test its handlers against the files at the Loco commit it runs against.
