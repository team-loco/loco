---
title: "Audit log"
---

The audit log records who did what in an organization, and the installation's own changes. An organization's admins and installation admins read it with `AuditService.ListAudit`, which pages newest first and can [check for new records](#new-records). `loco audit list` prints the same records from the terminal: newest first with their time, principal, action and target, for the current organization or the `--workspace` it names. `--since` and `--until` take a duration ago such as `24h` or an RFC 3339 time, `--actor`, `--actor-type`, `--action` (repeatable) and `--resource` map to the filters below, and `--limit` (50 by default) caps the count. The dashboard's Audit log page shows the same records.

The API keeps audit records for `AUDIT_RETENTION` (365 days by default). The retention job deletes an audit record only after that time and only when nothing references it. The same job deletes, after the same time, invitations that were claimed, revoked or expired and [elevations](self-hosting.md#elevation) that ended. The audit records about them stay for their own full time and keep the invited email address and the elevation's reason.

An audit record states who acted (the principal: a user, an API token or `system` for Loco itself), how they signed in (the credential), the target, the outcome and the request. The principal's name and email, the token's name and owner and the target's name are copied when the record is written, so renaming or deleting a user or revoking a token never changes a record. The client IP is the address the control plane's gateway saw. When every record shows one private address, the load balancer in front of the gateway hides the clients: see [Client addresses](../reference/installation.md#client-addresses).

When the API refuses a state-changing call for lack of permission, it writes a `denied` record of the action the call would have recorded, after the call's own changes roll back. Its target is the organization, workspace, resource or user the missing permission is on, and its outcome reason names that permission, such as `requires resource:write`; a call refused on the installation has no target and goes to the installation audit. A call the caller may not even see, answered as not found, is recorded the same way. Repeats by the same principal of the same action on the same target within a minute of the first each add one to that record's `repeat_count` and write no record of their own. Refused reads, and calls without a signed-in principal, write no record.

## Filters

`ListAudit` keeps the records that match every filter it is given:

| Field | Keeps |
| --- | --- |
| `org_id`, `installation_only` | One organization's records, or only the records that belong to no organization. Neither lists every record, which needs installation admin. |
| `workspace_id` | The workspace's records and the organization's own, which belong to no workspace. |
| `resource_id`, `environment_id` | The records about one resource or environment, which stay readable after it is deleted. |
| `start_time`, `end_time` | Records from the start (inclusive) to the end (exclusive) of the time they occurred. |
| `actions` | Records of these actions, such as `secret.set`, at most 100. |
| `actor_id` | The records one user or API token acted in. |
| `request_id` | The records of one request, by the request ID a record shows. |
| `target_id` | The records about one target, by its ID. |
| `actor_type` | The records of principals of one type: `user`, `api_token` or `system`; any other value is `InvalidArgument`. |

`include_total_count` sets `total_count`, exact up to 10,000.

## New records

A client that shows the log and keeps it current lists it once with `include_follow_cursor`, then calls `ListAudit` every few seconds with the last response's `follow_cursor` as the request's. Each such call returns at most `page_size` of the records saved since, and a new cursor. Call again at once while `more` is set. When `reload` is set the database failed over, and the client lists the log again. Each call checks the caller's permissions, as any other does. `EventService.ListEvents` works the same way.
