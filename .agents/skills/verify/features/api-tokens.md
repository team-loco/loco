# API tokens

API tokens let a person or a CI job call Loco without signing in. The Tokens page lists tokens owned by the organization or by the user, shows when each expires, and creates tokens in a drawer. The drawer picks which workspaces and resources a token may reach, and at what level. The token value is shown once. A separate page approves a command-line sign-in and shows which device is asking.

## Sub-features

- `token-list` lists tokens by owner (organization or personal) and marks expired ones.
- `token-limit` lets a user create a token under the per-owner limit when the only other token has expired.
- `token-duplicate` opens the drawer pre-filled from an existing token.
- `token-create` creates a token and shows its value once, with a slug-safe name.
- `access-picker` searches workspaces and resources on the server and adds them with a level.
- `access-member` limits a member's picker to what they can reach.
- `owner-filter` switches between `Personal` and organization tokens, kept in the URL.
- `device-login` approves a command-line sign-in and shows the asking device.

## How to get to it (user POV)

- Tokens page: `/tokens`. Sidebar: Organization section, `Tokens`. Owner filter in the URL: `/tokens?owner=org` and `/tokens?owner=user`.
- Personal tokens: user menu in the sidebar, `Personal access tokens` (goes to `/tokens?owner=user`).
- New token: button `New token` on the Tokens page, or the command menu action `New token` (goes to `/tokens?new=1`). Row menu `Actions for <token>` has `Duplicate`.
- Device sign-in: `/cli/device?code=<code>`, or `/cli/device` and type the code into `Device code`. Reached when the CLI opens the browser.
- CLI: `loco token create <name>` with `--scope`, `--expires`, `--entity-type user|org|workspace|resource` and `--entity-id`. `loco token list`, `loco token delete <name>` (`--yes` skips the prompt), `loco token show` (`--raw` prints the value). `loco login` (with `--device`) starts the device sign-in that the `/cli/device` page approves.

## Driving it with the tests/ui harness

Preconditions: scenario `tests/ui/fixtures/audit/scenario.json` (users `owner`, `workspace_admin`, `member`; org `acme`; workspaces `shared`, `sibling`, `private`). Seed resources once with `evidence.seed_resources(state, [{"workspace": "acme/shared", "name": "storefront-web", "service": service}, {"workspace": "acme/sibling", "name": "inventory-api", ...}, {"workspace": "acme/private", "name": "ledger", ...}])` and cache the result in `state["tokens_resources"]`. Create the first token with `call(state, "loco.token.v1.TokenService/CreateToken", {"name": "ci-source", "entityType": "ENTITY_TYPE_ORGANIZATION", "entityId": org, "expiresInSec": "3600", "scopes": [{"entityType": "ENTITY_TYPE_ORGANIZATION", "entityId": org, "scope": "SCOPE_READ"}]})`. Pass `storage={"loco:active-org:v1": org, "loco:active-workspace:v1": shared}` to `open_page` to set the active workspace.

- **Expired token leaves room.** `sql(state, f"INSERT INTO org_limit_overrides (org_id, tokens_per_entity, reason) VALUES ('{org}', 1, 'test'); UPDATE api_tokens SET expires_at = NOW() - INTERVAL '1 day' WHERE name = 'ci-source';")`. `page.goto(ui + "/tokens?owner=org")`. `page.get_by_text("expired 1d ago")` shows and `page.get_by_role("button", name="New token", exact=True)` is enabled. Undo with `DELETE FROM org_limit_overrides WHERE org_id = '<org>'` and set `expires_at = NOW() + INTERVAL '1 hour'`.
- **Duplicate.** `page.get_by_role("button", name="Actions for ci-source").click()`, `page.get_by_role("menuitem", name="Duplicate").click()`. Dialog `page.get_by_role("dialog", name="New token")` has `get_by_label("Name", exact=True)` with value `ci-source-copy`.
- **Create.** `name.fill("QA Token <script>")`, `drawer.get_by_role("button", name="Create token", exact=True).click()`. Dialog `page.get_by_role("dialog", name="Token created")` shows `qa-token--script-`. Click `Show token` and read `created.locator("[data-secret-value]").inner_text()`; it starts with `loco_`. Prove it works: `evidence.rpc(state["api_url"], token, "loco.token.v1.TokenService/GetScopes", {})` succeeds. Escape closes the dialog.
- **Picker lists.** With the active workspace `shared`, click `page.get_by_role("button", name="New token", exact=True).first` inside `expect_rpc(page, "loco.resource.v1.ResourceService/ListOrgResources", lambda body: body.get("orgId") == org and body.get("pageSize") == 40)`. Focus `drawer.locator('input[aria-label="Add a workspace or resource"]')`. In `page.get_by_role("listbox")` the options `storefront-web`, `private` and `inventory-api` (containing `sibling`) show. Collect `workspaceId` of every `/ListWorkspaceResources` request; `sibling` and `private` must not be in it.
- **Picker search.** `search.fill("ledg")` fires `ListOrgResources` with `query == "ledg"` and the `ledger` option contains `private`. `search.fill("sib")` fires `loco.workspace.v1.WorkspaceService/ListOrgWorkspaces` with `query == "sib"` and `pageSize == 40`, plus `ListOrgResources` with `query == "sib"`. The `sibling` option reads `Workspace: 1 resource`; `private` is gone.
- **Expand and add.** `workspace.get_by_role("button", name="Show resources in sibling").click()` fires `ListWorkspaceResources` for the sibling workspace with no `query`, and the search box reads `sibling/`. Click option `inventory-api`. `drawer.get_by_role("group", name="Level for inventory-api")` shows. Typing `shared/front` fires `ListWorkspaceResources` for `shared` with `query == "front"`.
- **Member picker.** Grant a resource only: `sql(state, "INSERT INTO user_scopes(user_id,scope,entity_type,entity_id) VALUES ('<member id>','read','resource','<inventory id>');")`. As `member`, `page.goto(ui + "/tokens?owner=user")`, `New token`. Options `shared` shows, `private` does not, `sibling` contains `No access`. Expanding `sibling` shows `inventory-api` without `No access`; clicking it adds the `Level for inventory-api` group.
- **Owner filter.** Create a user token with `call(state, "loco.token.v1.TokenService/CreateToken", {"name": "laptop", "entityType": "ENTITY_TYPE_USER", "entityId": owner_id, ..., "scopes": [{"entityType": "ENTITY_TYPE_WORKSPACE", "entityId": outside, "scope": "SCOPE_READ"}]})` where `outside` is a workspace in another org. `page.goto(ui + "/tokens")`, click `page.get_by_role("group", name="Owner").get_by_role("button", name=re.compile(r"^Personal"))`. URL gets `owner=user`. After `page.reload()` the button has `aria-pressed="true"`. The `laptop` row shows `outside workspace`.
- **Device sign-in.** Start a login with an HTTP POST to `state["api_url"] + "/loco.auth.v1.AuthService/StartDeviceLogin"` with body `{}` and a `User-Agent` of `loco/v1.2.3 (darwin arm64; build-box)`; the response has `userCode`. `page.goto(ui + "/cli/device?code=" + code)`. `page.locator('dl[aria-label="Requesting device"]')` contains `Loco CLI on build-box`, `macOS arm64, v1.2.3` and `127.0.0.1`. Without a code, `page.get_by_label("Device code").fill(code)` shows the same address. Signed out (`open_page(browser, user=None, state=state)`) the page shows `Check that this matches your terminal`, `page.locator("output")` has the code and `page.get_by_role("button", name="Continue", exact=True)` is visible.
- **Proof.** `page.screenshot(path=out / "api-tokens-created.png")` with the Token created dialog open, `page.screenshot(path=out / "api-tokens-picker.png")` with the picker listbox open, `page.screenshot(path=out / "api-tokens-device.png")` on the device page. `out` is `tests/ui/out/verify/api-tokens`.

## Gotchas

- Mask the value in every screenshot. Take the proof before pressing `Show token`, or crop it out.
- The state file is rewritten after seeding (`evidence.write_json(Path(args.state), state)`). A second run against the same state reuses `state["tokens_resources"]` and does not reseed.
- A token created by `call(...)` before the limit test is named `ci-source` on purpose. The limit test and the duplicate test both depend on it.
- The limit override and the expiry edit must be undone with SQL, or the later `New token` clicks hit the limit.
- Names are slugged: `QA Token <script>` is shown as `qa-token--script-` in the Token created dialog. Assert the slug.
- The picker asks the server for one page of 40 workspaces and resources. A search without a slash matches resources across workspaces. A `workspace/` prefix scopes to that workspace.
- A `member` sees a workspace it cannot reach as `No access`; a resource granted inside it is listed and addable. The `private` workspace is not offered at all.
- The device page reads the User-Agent of the request that started the login. Use a custom agent in the start request, not the browser's.
