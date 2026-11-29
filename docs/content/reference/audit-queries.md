---
title: "Audit queries"
---

An audit query selects audit records by who acted, what they acted on, the action, the outcome and the request, and operational events by producer, target, type, severity, region, reason and resource. The dashboard's audit log search and the `query` field of `AuditService.ListAudit` and `StreamAudit` read audit records; `loco resource events --query` and the `query` field of `EventService.ListEvents` and `StreamEvents` read operational events. Both take the same syntax as [log queries](log-queries.md), with the fields below. The organization, workspace, resource, environment, time range and, for events, deployment stay separate request fields.

```text
@type:member.* -@actor_type:system ada
```

This query matches membership changes, apart from those Loco made itself, whose principal or target mentions `ada`.

## Audit records

The API keeps audit records for `AUDIT_RETENTION` (365 days by default) and operational events for `EVENTS_RETENTION` (90 days by default). The retention job deletes an audit record only after that time and only when nothing references it.

A search of audit records can read every record in scope when few match, so a `ListAudit` or `StreamAudit` read with a `query` runs for up to `AUDIT_SEARCH_TIMEOUT` (60 seconds by default), past `DATABASE_STATEMENT_TIMEOUT`.

An audit record states who acted (the principal: a user, an API token or `system` for Loco itself), how they signed in (the credential), the target, the outcome and the request. The principal's name and email, the token's name and owner and the target's name are copied when the record is written, so renaming or deleting a user or revoking a token never changes a record.

When the API refuses a state-changing call for lack of permission, it writes a `denied` record of the action the call would have recorded, after the call's own changes roll back. Its target is the organization, workspace, resource or user the missing permission is on, and its outcome reason names that permission, such as `requires resource:write`; a call refused on the installation has no target and goes to the installation audit. A call the caller may not even see, answered as not found, is recorded the same way. Repeats by the same principal of the same action on the same target within a minute of the first each add one to that record's `repeat_count` and write no record of their own. Refused reads, and calls without a signed-in principal, write no record.

### Text

A word or a quoted phrase matches records where any of these contains it, ignoring case:

- the principal's name or email
- the target: its ID and name, the name, domain or secret names in the record's data, and the names of the resource, workspace and environment it happened in
- the action, such as `secret.set`
- the outcome reason, and the reason, message, deployment or build ID the record's data names

Text also matches records whose request ID equals it exactly. `%`, `_` and `\` match themselves.

### Fields

| Field | Matches |
| --- | --- |
| `@actor` | The principal's user ID or token ID, or the name or email the record holds, ignoring case. |
| `@actor_type` | The principal: `user`, `api_token` or `system`. |
| `@target` | The target's ID or name, the name, domain or secret name in the record's data, or the name of the resource, workspace or environment it happened in, ignoring case. |
| `@type` | The action, such as `deployment.requested`. |
| `@outcome` | `succeeded`, `denied` or `failed`. |
| `@request` | The request ID. |
| `@resource` | The ID of the resource the record is about, which matches after the resource is deleted, or its current name or slug, ignoring case. |

## Operational events

An operational event is what a component observed, such as a build failing, a rollout becoming ready or a replica crashing. It names its producer, never a person: a cluster's `agent`, `builder` or `controller` with the cluster's ID, the `api`, or the `scheduler` that runs Loco's background jobs.

### Text

A word or a quoted phrase matches events where any of these contains it, ignoring case:

- the producer type
- the target: the ID of the event's subject and the name, domain or names in its data
- the names of the resource, workspace and environment the event happened in
- the event type, such as `deployment.failed`, and its title on the dashboard, such as `Degraded in us-va-1`
- the region, the reason and the producer's message, and the deployment or build ID it names

Text also matches events whose request ID equals it exactly. `%`, `_` and `\` match themselves.

### Fields

| Field | Matches |
| --- | --- |
| `@producer` | The producer type, such as `agent`, or the ID of the producer's cluster. |
| `@target` | The ID of the event's subject, or the name, domain or name in its data, or the name of the resource, workspace or environment it happened in, ignoring case. |
| `@type` | The event type, such as `deployment.created`. |
| `@request` | The request ID. |
| `@severity` | How the dashboard's Events view grades the event: `error` for a failed build or deployment or a crashed deployment, `warning` for a degraded resource, `normal` otherwise. |
| `@region` | The region the event names, or the regions it names joined with `, `, ignoring case. |
| `@reason` | The reason the event records, such as `out_of_memory`, ignoring case. |
| `@resource` | The name or slug of the resource the event happened in, ignoring case. |

`start_time` and `end_time` select events by when their producer observed them.

## Matching

`@type`, `@actor_type`, `@outcome`, `@producer` and `@request` match case-sensitively. A value ending in `*` matches values that start with it: `@type:secret.*`, `@actor:ada*`. These fields hold no numbers, so comparisons and ranges such as `@type:>1` are rejected, and so are other field names.

`-` before a term keeps the records it does not match, including those without that value: `-@request:7f1c0a3e-2b44-4c8e-9a51-6d0e8b2f4c19` keeps records that have no request ID. `AND`, `OR` and parentheses combine terms as in [log queries](log-queries.md#combining-terms).

## Examples

| Query | Finds |
| --- | --- |
| `@actor:ada@acme.test` | everything one person did |
| `@actor_type:system` | changes Loco made by itself, such as pruning build history |
| `@type:secret.* DATABASE_URL` | changes to one secret |
| `@target:shop.example.com` | the history of one domain |
| `@type:member.* -@actor_type:system` | membership changes people made |
| `7f1c0a3e-2b44-4c8e-9a51-6d0e8b2f4c19` | the records of one request |

## Errors

A query the API cannot parse fails with `InvalidArgument`, a `google.rpc.BadRequest` violation on `query` and a `google.rpc.ErrorInfo` with reason `QUERY_SYNTAX` whose `position` metadata counts characters from 1:

```text
@type does not compare numbers at position 1
unknown field @status at position 5
```
