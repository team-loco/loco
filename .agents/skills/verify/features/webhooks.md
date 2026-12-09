# Webhooks

Webhooks send workspace events to an address the user owns. The Webhooks page lists each webhook with its endpoint, its events and a strip of recent deliveries. A drawer shows every delivery, filters to failing ones, pages through them and redelivers one. Workspace admins create, edit, rotate the signing secret of and delete webhooks. The same suite also checks workspace environments on the Settings page, which sits beside webhooks in the workspace navigation.

## Sub-features

- `hook-create` creates a webhook with chosen events and shows the signing secret once.
- `hook-create-named` creates a webhook with an optional name from a link that preselects events.
- `hook-delete` deletes a webhook after confirmation and shows the empty state.
- `hook-deliveries` opens the delivery drawer with counts, a Failing filter and paging.
- `hook-redeliver` redelivers one delivery.
- `hook-edit` changes the endpoint and the events.
- `hook-rotate` rotates the signing secret with a grace period.
- `hook-limit` blocks a new webhook at the workspace limit.
- `env-edit` edits an environment's name and description.
- `env-create` creates an environment and derives its slug.

## How to get to it (user POV)

- Webhooks page: `/org/<org>/wks/<workspace>/webhooks`. Sidebar: Workspace section, `Webhooks`. The link shows only to people with admin on the workspace. The command menu action `New webhook` goes to the same page.
- New webhook dialog: button `New webhook` on the page, or `/org/<org>/wks/<workspace>/webhooks?new=1&types=build.failed` to open it with events preselected.
- Delivery drawer: button `Deliveries for <endpoint>` on a row. Drawer menu `Actions for <endpoint>` has `Edit` and `Rotate signing secret`. Row menu `Actions for <endpoint>` has `Delete`.
- Environments: `/org/<org>/wks/<workspace>/settings?scope=workspace`. Sidebar: Workspace section, `Settings`. The `Environments` region has `Edit <env>`, `Manage secrets`, `Manage resources` and `New environment`.
- CLI: none for webhooks. No `loco` command lists, creates or deletes a webhook. Use the UI or the `loco.webhook.v1.WebhookService` API. No `loco` command edits environments either.

## Driving it with the tests/ui harness

Preconditions: scenario `tests/ui/fixtures/webhooks/scenario.json` (one user, `owner`, org `acme`, workspace `acme/shared`, no grants). No seed helper. Create the webhook with `call(state, "loco.webhook.v1.WebhookService/CreateWebhook", {"workspaceId": workspace, "url": "https://hooks.invalid/loco", "eventTypes": ["resource.created"]})["webhook"]`. Seed deliveries with one `sql(...)` transaction that inserts 31 `audit_log` rows with `action='resource.created'` (a trigger creates the `webhook_deliveries`), then sets each delivery's `status` from `mod(audit_seq,3)` (`0` failed, `1` succeeded, `2` pending), sets `next_attempt_at=NOW()+INTERVAL '1 day'`, and deletes the matching `river_job` rows with `kind='webhook_delivery'` so nothing is sent. To track requests: `page.on("request", ...)` collecting `(req.url.rsplit("/", 1)[-1], req.post_data_json)` for URLs containing `loco.webhook.v1.WebhookService/`.

- **Create.** `page.goto(ui + f"/org/{org}/wks/{workspace}/webhooks")`. Click `page.get_by_role("button", name="New webhook", exact=True).first`. Fill `page.get_by_role("textbox", name="Endpoint URL", exact=True)`. Click `Choose events`. In `page.get_by_role("group", name="Events to send", exact=True)` click checkbox `re.compile(r"^Builds ")`, button `Show builds events`, checkbox `build.failed`. Click `Create webhook`. Dialog `Signing secret` and button `Copy signing secret` show. Click `Done`; the `New webhook` button has focus. Read back: `call(state, "loco.webhook.v1.WebhookService/ListWebhooks", {"workspaceId": workspace})["webhooks"]`.
- **Open deliveries.** Click `page.get_by_role("button", name="Deliveries for https://hooks.invalid/loco", exact=True)`. Drawer `page.get_by_role("dialog", name="hooks.invalid")` shows `build.created` and a button matching `^Failing`. Escape closes it.
- **Delete.** `page.get_by_role("button", name="Actions for https://hooks.invalid/loco", exact=True).click()`, menuitem `Delete`, alertdialog `Delete webhook?` button `Delete webhook`. Heading `No webhooks yet` shows.
- **Delivery strip and counts.** After the SQL seed and `page.reload()`, the row's third cell has `get_by_role("img")` (the strip). In the drawer `get_by_role("list", name="Deliveries", exact=True)` has 25 `li`. Button `^All\b` has `aria-pressed="true"` and text `All31`. Compare with `sql(state, f"SELECT COUNT(*) FROM webhook_deliveries WHERE webhook_id='{hook_id}';")` and `... AND mod(audit_seq,3)<>1` for the Failing count.
- **Failing filter.** Click `^Failing\b`. The list shows only `Failed` or `Retrying` rows, and a `ListWebhookDeliveries` request has `failing` true. `All` returns 25 rows.
- **Paging.** `drawer.get_by_role("button", name="Next page", exact=True)` shows `26–31 of 31` and 6 rows. The request has `pageToken` and no `includeTotalCount`. `drawer.get_by_role("button", name="50", exact=True)` shows `1–31 of 31` with `pageSize == 50`. `25` restores the page size.
- **Redeliver.** In the Failing view click `deliveries.get_by_role("button", name="Redeliver resource.created", exact=True).first` inside `expect_rpc(page, "RedeliverWebhookDelivery", lambda body: body.get("webhookId") == hook_id)`. Toast `Redelivering resource.created` shows.
- **Edit.** In the drawer click `Actions for https://hooks.invalid/loco`, menuitem `Edit`. Dialog `Edit webhook`. Fill `Endpoint URL` with `https://hooks.invalid/updated`, press `All events`, click `Save`. Read back: `ListWebhooks` returns the new URL for `hook_id`.
- **Rotate.** Drawer menu `Actions for https://hooks.invalid/updated`, menuitem `Rotate signing secret`. Dialog `Rotate signing secret`, press `1 hour`, press `Rotate`. Dialog `New signing secret`: click `Show signing secret`, read `[data-secret-value]`, which matches `whsec_\S+`. Click `Done`. A `RotateWebhookSecret` request has `gracePeriodSeconds == 3600`. The drawer shows `Also signed with the previous secret until`.
- **Named webhook.** `page.goto(ui + f"/org/{org}/wks/{workspace}/webhooks?new=1&types=build.failed")`. Dialog `New webhook in shared`. Fill `Endpoint URL` and `Name (optional)` (`Billing alerts`), click `Create webhook`, then `Done` on the secret dialog. The row button `Deliveries for https://hooks.invalid/named` contains `Billing alerts` and `hooks.invalid/named`.
- **Limit.** `sql(state, f"INSERT INTO org_limit_overrides(org_id, webhooks_per_workspace, reason) VALUES('{org}', 2, 'fixture');")`, then `page.reload()`. `page.get_by_role("link", name="Workspace limit reached", exact=True)` shows and `New webhook` is disabled. Remove the override with `DELETE FROM org_limit_overrides WHERE org_id='<org>'` in a `finally`.
- **Edit an environment.** `page.goto(ui + f"/org/{org}/wks/{workspace}/settings?scope=workspace")`. In `page.get_by_role("region", name="Environments", exact=True)` click `Edit production`. Dialog `Edit production` shows `Name` = `production`. Fill `Description` (`Customer traffic`) and `Name` (`Production EU`), click `Save`. Both texts show in the region. Row links `Manage secrets` go to `<workspace url>/secrets?env=production` and `Manage resources` to `<workspace url>/resources?env=production`; the `Switch environment` title control then reads `Production EU`.
- **Create an environment.** Click `New environment`. Dialog name matches `^New environment in `. Fill `Name` with `QA Preview 🚀`, click `Create` inside `expect_rpc(page, "CreateEnvironment", lambda body: body.get("name") == "QA Preview 🚀")`. The request has no `slug`. Read back: `sql(state, "SELECT slug FROM environments WHERE name='QA Preview 🚀';")` is `qa-preview`.
- **Proof.** `page.screenshot(path=out / "webhooks-deliveries.png")` with the drawer open on the Failing view, `page.screenshot(path=out / "webhooks-created.png")` on the list after creation, `page.screenshot(path=out / "webhooks-environments.png")` on Settings. `out` is `tests/ui/out/verify/webhooks`.

## Gotchas

- Insert deliveries through `audit_log` so the real trigger creates them. Inserting `webhook_deliveries` directly skips that path.
- Delete the queued `river_job` rows in the same transaction, or the worker sends the deliveries and rewrites the fixed statuses.
- A new webhook to `hooks.invalid` shows a `Failing` filter in its drawer; the create journey waits for that button.
- Only people with admin on the workspace see `Webhooks` in the sidebar. A member with `read` or `write` cannot reach the page from navigation.
- The environment name `Production EU` changes what the `Switch environment` control reads, but the `env=` URL value stays `production`.
- The 25 rows per delivery page are the default; sizes `25` and `50` are buttons in the drawer footer. Counts are requested only on the first page.
- The signing secret is shown once. Take the proof screenshot with it hidden, and rotate again if it was lost.
