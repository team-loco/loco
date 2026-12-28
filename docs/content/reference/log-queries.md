---
title: "Log queries"
---

A log query selects log lines by their text, their fields and their attributes. The dashboard's logs view, `loco resource logs --query` and the `query` field of `QueryLogs`, `QueryLogBuckets` and `TailLogs` all take the same syntax, and the API parses it. Traces and metrics take the same syntax with their own fields; see [trace queries](#trace-queries) and [metrics queries](#metrics-queries).

```text
level:error -path:/healthz (timeout OR "connection reset")
```

This query matches error lines that are not for `/healthz` and that hold the word `timeout` or the phrase `connection reset`.

## Text

A word, such as `timeout`, matches lines whose message holds it as a whole word, ignoring case: `timeout` matches `Timeout: upstream` but not `timeouts` or `requesttimeout`. A word is a run of ASCII letters and digits and of characters outside ASCII; every other ASCII character, such as a space, `_`, `-` or `.`, separates words. A character outside ASCII is part of the word next to it, whether it is a letter or punctuation: `“timeout”` and `timeout…` are words of their own, and `timeout` does not match them. Letters outside A to Z, such as `É`, match their case exactly.

A quoted phrase, such as `"payment failed"`, matches lines that hold the phrase as written, ignoring case, with whole words at its ends: it matches `Payment failed: card declined` but not `payment failed2` or `payment was failed`. Text with punctuation, such as `status_ok`, `100%` or `user@example.com`, works the same way. Text with no letters or digits, such as `%`, matches anywhere in the message. Inside quotes, write `\"` for a quote and `\\` for a backslash.

A word that starts with a key and a colon, such as `level:error`, is a [field](#fields); a key starts with a letter or `_` and holds letters, digits and `_.-/`. A word that ends at its colon stays text, so `Error: connection refused` searches for those three words. Other text of that shape, such as a URL or `localhost:8080`, needs quotes to stay text: `"http://example.com"`. A word that starts with `@` is a [message field](#message-fields).

## Fields

`key:value` matches lines whose field `key` equals `value`. Keys are case-sensitive.

| Field | Matches |
| --- | --- |
| `level` | The level: `error`, `warn`, `info` or `debug`. A line's OpenTelemetry severity number sets its level (1–8 debug, 9–12 info, 13–16 warn, 17–24 error); a line without one takes it from its severity text, ignoring case, such as `Warning`, `ERR` or `fatal`, and is info otherwise. Those texts work as values too, so `level:warning` matches warn lines. Any other value is an error. |
| `resource` | The resource with this name, ignoring case. |
| `trace` | The OpenTelemetry trace ID, ignoring case. |
| `replica` | The replica: its pod name after its workload's name, such as `7c41e9-x2kd9` for the pod `resource-<id>-7c41e9-x2kd9`. |
| `build` | The build ID of a build log. |
| `run` | The ID of a job's run: the lines of every attempt of that run. Takes the whole ID, as `loco resource runs` prints it. |
| `region` | The region the line was recorded in, ignoring case. |
| any other key | The log attribute of that name, or the resource attribute when the line has no such log attribute. |

The built-in fields take precedence over attributes with the same name. Keys starting with `loco.` are reserved; use `resource`, `region` and `build` instead.

A line with an HTTP method or status code attribute also has it under a short name: `method` reads `http.request.method`, and `status_code` reads `http.response.status_code`. Lines that arrive with the older names `http.method` and `http.status_code` are stored under the current names. A line that has its own `method` or `status_code` attribute keeps it.

A value that contains a space, a colon, `..`, a quote or a parenthesis must be quoted: `path:"/a:b"`, `path:"../etc"`. A quoted value matches exactly.

## Message fields

`@path:value` matches lines whose message is JSON and holds `value` at `path`. Keys are joined by `.` and array elements are counted from 0 in brackets: `{"user":{"id":"42"},"roles":["admin"]}` matches `@user.id:42` and `@roles[0]:admin`. A message sent as a structured OpenTelemetry body is stored as JSON and reads the same way. Path keys are letters, digits, `_`, `-` and `/`; a JSON key that holds a `.` or other characters can't be written as a path.

Strings, numbers and `true` or `false` compare as text, and numbers read in their shortest form, so `1.50` in a message matches `@amount:1.5`. A line whose message is not JSON, or has no value at the path, matches the field's negation, as a line without an attribute does; `@nickname:""` matches only lines whose message holds an empty string as `nickname`. Prefixes, numbers and ranges below work on message fields too. To use the message text index, a message field first looks for the words of its path and value in the raw message, so a message that writes plain ASCII letters or digits as `\u` escapes, such as `\u0041` for `A`, or a whole number with an exponent, such as `4.2e1`, does not match.

## Prefixes

A value ending in `*` matches values that start with it: `path:/api/*` matches `/api/orders` and `/api/cart`. `*` works only at the end of an unquoted value.

## Numbers

| Query | Matches |
| --- | --- |
| `status:>499` | greater than 499 |
| `status:>=500` | 500 or more |
| `duration_ms:<100` | less than 100 |
| `@duration_ms:<=100` | 100 or less, read from the JSON message |
| `status:200..299` | from 200 to 299, both included |

A line whose field is missing or is not a number does not match a number comparison.

## Combining terms

Terms separated by spaces must all match. `AND` says the same explicitly, `OR` matches either side, and parentheses group terms. `AND` and `OR` are operators only in capitals; lower-case `and` and `or` are words to search for. Without parentheses, `AND` binds tighter than `OR`, so `a b OR c` means `(a b) OR c`.

`-` before a term, a field or a group matches the lines it does not: `-level:debug`, `-"health check"`, `-(method:GET OR method:HEAD)`. A line that does not have the field matches its negation, so `-path:/healthz` keeps lines without a path.

## Examples

| Query | Finds |
| --- | --- |
| `level:error` | errors |
| `-level:debug -level:info` | everything but debug and info lines |
| `resource:api level:warn` | warnings from the `api` resource |
| `method:POST path:/api/*` | POST requests under `/api/` |
| `status:>=500` | requests that failed with a server error |
| `duration_ms:1000..5000` | requests that took one to five seconds |
| `trace:4bf92f3577b34da6a3ce929d0e0e4736` | every line of one trace |
| `@user.id:42 -level:debug` | a user's lines from a JSON message, without debug output |
| `"connection refused" OR "connection reset"` | either phrase |
| `(level:error OR status:>=500) -path:/healthz` | failures outside health checks |

## Trace queries

The dashboard's traces view and the `query` field of `ListTraces` and `QueryTraceBuckets` take the same syntax, with fields of their own. A trace query selects whole traces: a field matches a trace when any of its spans matches it, so `user.id:42` finds every trace with a span whose `user.id` is `42`, and `-user.id:42` finds the traces with no such span. Spans have no message, so a trace query rejects `@path` fields.

For a relative time range, open the time selector and choose **Live** to refresh the trace list, totals and histogram every five seconds. **Pause** holds the current time window. Moving to another results page or zooming the histogram to an absolute range pauses Live.

Text matches anywhere in the root span's name, ignoring case: `checkout` matches a trace whose root span is `POST /Checkout` or `checkoutItems`.

| Field | Matches |
| --- | --- |
| `status` | `error` when any span failed, otherwise `ok`, ignoring case. |
| `duration` | The trace's duration in milliseconds, from its first span's start to its last span's end, compared as a number: `duration:>500`, `duration:100..250`. |
| `span` | Traces with a span of this whole name, ignoring case. A value ending in `*` matches names that start with it: `span:"GET /cart"`, `span:get*`. |
| `spans` | The number of spans in the trace, compared as a number: `spans:>5`, `spans:2..10`. |
| `trace` | The OpenTelemetry trace ID, ignoring case. A value ending in `*` matches IDs that start with it. |
| `resource` | Traces with a span from the resource with this name, ignoring case. |
| any other key | The span attribute of that name, or the resource attribute when the span has no such span attribute. |

Traces have no field for the Loco region: `region:us-ca-1` reads an attribute named `region`. Keys starting with `loco.` are reserved. Traces count only the spans within the time range and the resources and environment the request selects, so a span outside them does not make its trace match.

`ListTraces` pages continue after the last trace's sort value and ID. Keep the same scope, time range, query and order when using a page token. A new trace arriving before that position does not shift the next page. Results are live: more spans can change a trace's name, start time, duration, status or span count and move it in the selected order. Refresh from the first page to see those changes; a fixed time range is not a snapshot of received data.

| Query | Finds |
| --- | --- |
| `status:error` | traces with a failed span |
| `duration:>1000 -resource:worker` | traces over a second without a `worker` span |
| `http.route:/api/* http.response.status_code:>=500` | traces with a server error under `/api/` |
| `checkout (user.id:42 OR user.id:7)` | `checkout` traces of either user |

### Trace columns

The **+** at the right of the traces table's header adds columns. Its list holds the standard columns and the attribute names of the root spans on the page, grouped by namespace: type `http.` to see the HTTP ones. **Add attribute** adds any other key. An attribute column shows the root span's value, with the span attribute taking precedence over a resource attribute of the same key, and `—` when the root span has neither. The column describes the root span only; a query still matches any span of the trace. A table shows at most 32 attribute columns, each key at most 256 bytes. The chosen columns stay in the page URL's `traceCols` parameter, attribute keys with an `attr:` prefix.

The table reads the columns with a second `ListTraces` call limited to the trace IDs on the page, so the list keeps its order while values load. Three `ListTracesParams` fields serve it:

| Field | Effect |
| --- | --- |
| `trace_ids` | Lists only these traces, up to 200 lowercase 32-character hex IDs. The scope still applies: an ID from another workspace, environment or resource returns nothing. |
| `attribute_keys` | Up to 32 root span attribute keys to return in each summary's `attributes`. A key the root span lacks is left out; an empty value stays empty. Needs `trace_ids`. |
| `include_attribute_keys` | Returns the root span's span and resource attribute names in `available_attribute_keys`, sorted. Needs `trace_ids`. |

The installation service's `ListTraces` takes the same fields for Loco's own traces.

## Metrics queries

The `query` field of `QueryMetrics` and `QueryRequestMetrics` takes the same syntax. A metrics query selects data points: a field matches the points that hold its value, and a point without the field matches the field's negation. Metrics have no message, so a metrics query rejects text and `@path` fields.

| Field | Matches |
| --- | --- |
| `resource` | The resource with this name, ignoring case. |
| `region` | The region the point was recorded in. The value matches as written or in lower case, so `US-CA-1` finds `us-ca-1`. |
| `replica` | The replica, written as in log queries. |
| any other key | The data point attribute of that name, or the resource attribute when the point has no such attribute. `QueryRequestMetrics` reads the gateway's access log, whose attributes include `method` and `response_code`. |

The other fields of log and trace queries, such as `level`, `trace` and `status`, do not apply to metrics, and a metrics query that uses one fails. Keys starting with `loco.` are reserved. The query applies within the request's scope: it never returns a resource the caller cannot read.

The dashboard's metrics view builds the query from its resource and region lists: two resources and a region become `(resource:api OR resource:web) region:us-ca-1`. A query from a link or from another view that the lists cannot show, such as `-resource:api`, appears as it is written, with a **Clear** button. Choosing from a list replaces it.

| Query | Finds |
| --- | --- |
| `resource:api region:us-*` | points of the `api` resource in regions that start with `us-` |
| `(resource:api OR resource:web) -region:us-ca-1` | points of either resource outside `us-ca-1` |

## Moving between logs, metrics and traces

The dashboard keeps the range and part of the query when you move between these views. It keeps each term whose fields both views read alike: `resource` everywhere, and `region` and `replica` between logs and metrics. It drops other terms, such as `level:error` or text. A group, or a query with `OR`, moves whole when both views read all its fields alike and is dropped otherwise: `resource:api OR region:us-ca-1` reaches metrics as written, and `resource:api OR level:error` does not reach it.

Picking a second value of a field from the filter box's suggestions matches either value: `region:us-ca-1` and a pick of `eu-west-1` become `(region:us-ca-1 OR region:eu-west-1)`.

## Limits and errors

A query is at most 4096 bytes, with at most 100 terms and 16 levels of parentheses and negation. A query the API cannot parse fails with `InvalidArgument` and a message that names the problem and its position, counted in characters from 1:

```text
unclosed ( at position 1
quote values that contain : at position 6
```
