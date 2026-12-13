# Organization access

Organization access lets people manage who belongs to an organization and what they can reach. The Organizations page lists a user's organizations with role, workspace and member counts, and creates new ones. The Team page lists members, changes roles, grants per-workspace access, removes people and sends invitations. Admins change roles and access. Members see the same page with those controls disabled.

## Sub-features

- `orgs-list` shows the organizations table with role, counts and a row action menu.
- `org-create` creates an organization from the Organizations page, with a name-taken check.
- `org-create-sidebar` creates an organization from the org switcher and recovers if its first workspace fails.
- `org-paging` pages organizations 25 at a time.
- `role-change` changes a member's role between Member and Admin from the role button or the row menu.
- `workspace-filter` filters the team list by workspace with a server-side search.
- `access-drawer` edits one person's per-workspace access (None, Read and more) with state kept in the URL.
- `member-remove` removes a member after confirmation.
- `role-readonly` shows disabled role and access controls to a non-admin.
- `invite` sends an invitation with a role, copies the link and resends an expired one.

## How to get to it (user POV)

- Organizations list: `/organizations`. Open it from the user menu item `Organizations` in the sidebar. New organization dialog: `/organizations?new=1`.
- Row actions: `Actions for <org>` on an organization row gives `Settings` and `Delete organization`. Delete goes to the org settings page at `#organization-danger`.
- Org switcher: top bar control `Switch organization`, menu item `New organization`. Workspace switcher: `Switch workspace`.
- Team page: `/org/<org>/team`. Sidebar: Organization section, `Team`. `/team` redirects to the active org's team page.
- Filters and drawer on the Team page: URL params `ws=<workspace>`, `access=<user>`, `af=all`, `aq=<search>`, `pages=<tokens>`.
- Invite dialog: `/org/<org>/team?invite=1`. The command menu action `Invite people` opens it.
- CLI: `loco org list`, `loco org create [name]`, `loco org update <name-or-id>`, `loco org delete <name>`, `loco org invitation create <email>` (prints `Invited <email>` and `Link: ...`), `loco org invitation list|resend|revoke`, `loco org member list|set-role|remove` (by email) and `loco org limits`. The CLI has no command for granting workspace access; that is UI and API only.

## Driving it with the tests/ui harness

Preconditions: scenario `tests/ui/fixtures/org-roles/scenario.json`. Users: `owner` (Olivia Owner, org admin), `member` (Max Member), `leaver` (Lee Leaver, listed by name only, no login). Org `acme` with workspaces `shared` and `sibling`. `member` has `read` and `write` on `acme/shared`. No seed helper is called. The journey writes rows with `sql(state, ...)` and calls the API with `call(state, ..., user="member")`. Open pages with `open_page(browser, state=state)` for `owner` and `open_page(browser, "member", state=state)` for the member.

- **Organizations table.** `page.goto(state["ui_url"] + "/organizations")`. `page.get_by_role("table", name="Organizations", exact=True)` has column header `Workspaces`, text `Admin`, and the row `get_by_role("row", name="Open acme", exact=True)` with `2` in cell 2 and `3` in cell 3. `page.get_by_role("button", name="Actions for acme", exact=True).click()` shows menuitem `Settings`. Click menuitem `Delete organization`. URL ends `#organization-danger` and the `Delete organization` button is in the viewport.
- **Create an organization.** `page.goto(ui + "/organizations?new=1")`. Dialog `page.get_by_role("dialog", name="New organization", exact=True)`. For `acme` and `ACME`, `expect_rpc(page, "ListUserOrgs", lambda body: body.get("name") == "acme")` wraps `name.fill(...)`. `<name> is taken.` shows and `Create` is disabled. Fill `  Acme & Partners 🚀  `, click `Create` inside `expect_rpc(page, "CreateOrg", lambda body: body.get("name") == "Acme & Partners 🚀")`. The request body is exactly `{"name": "Acme & Partners 🚀"}`. The dialog closes and the URL is `/org/<new>/wks/<default workspace>`. Read back: `call(state, "loco.workspace.v1.WorkspaceService/ListOrgWorkspaces", {"orgId": new})` returns one workspace named `default`. Clean up with `call(state, "loco.org.v1.OrgService/DeleteOrg", {"orgId": new})`.
- **Create from the switcher.** `page.get_by_title("Switch organization", exact=True).click()`, menuitem `New organization`. With `context.route("**/loco.workspace.v1.WorkspaceService/CreateWorkspace", ...)` returning 503, click `Create`. `Workspace creation unavailable.` shows, the name field is disabled and `Create` is enabled. After `context.unroute(...)`, `Create` again fires `expect_rpc(page, "CreateWorkspace", lambda body: body.get("orgId") == org)` and no second `CreateOrg`.
- **Change a role from the button.** `page.goto(ui + f"/org/{org}/team")`. `page.get_by_role("button", name="Change role for Max Member", exact=True)` reads `Member`. Click it, menuitem `re.compile(r"^Admin")`, then confirm with `page.get_by_role("button", name="Change role", exact=True)`. The button reads `Admin`. The `Olivia Owner` role button reads `Admin` and is disabled.
- **Change a role from the row menu.** `page.get_by_role("button", name="Actions for Max Member", exact=True).click()`, menuitem `Change role`, menuitem `Member`, confirm `Change role`. The role reads `Member` again.
- **Filter by workspace.** `page.get_by_role("button", name="Workspace", exact=True).click()`. Fill `page.get_by_placeholder("Find a workspace", exact=True)` with `sib` inside `expect_rpc(page, "ListOrgWorkspaces", lambda body: body.get("query") == "sib")`. Only the `sibling` option shows. Choose `shared`. URL gets `ws=`. The row `Lee Leaver` disappears. `Clear workspace filter` brings it back. `page.goto(path + f"?ws={sibling}")` puts `sibling` first in `Max Member`'s row with `+1 more`.
- **Access drawer.** Row menu, menuitem `Workspace access`. Dialog `page.get_by_role("dialog", name="Max Member")` and URL gets `access=`. Group `Access to shared` shows; `Access to sibling` does not until `All workspaces` is pressed (URL gets `af=all`). Fill `get_by_label("Search workspaces", exact=True)` with `sib` (URL gets `aq=sib`, request has `query == "sib"`). After `page.reload()` the search value, and `aria-pressed="true"` on `All workspaces`, are restored. In group `Access to sibling` press `Read`; it gets `aria-pressed="true"`. Press `None` on a group to drop it. Escape closes the drawer and clears `access`, `aq` and `af` from the URL.
- **Remove a member.** Row menu for `Lee Leaver`, menuitem `Remove from acme`, alertdialog contains `Remove Lee Leaver?`, click `Remove`. Toast `Removed Lee Leaver` shows and the row is gone.
- **Role read-only.** `call(state, "loco.org.v1.OrgService/SetOrgMemberRole", {"orgId": org, "userId": owner_id, "role": "ORG_ROLE_MEMBER"}, user="member")` demotes the owner after `member` was promoted. After `page.reload()` both role buttons are disabled. Restore both roles with the same call.
- **Member view.** As `member`, `call(state, "loco.workspace.v1.WorkspaceService/CreateMember", {"workspaceId": sibling, "userId": member_id, "scopes": ["read"]})` as owner first. On the team page `Change role for Max Member` is disabled. `All workspace access for Max Member` opens a drawer where `Access to sibling` has `None` disabled.
- **Organizations paging.** Seed with `sql(state, "WITH made AS (INSERT INTO organizations (name, created_by) SELECT 'paged-' || lpad(g::text, 2, '0'), '<owner id>' FROM generate_series(1, 26) g RETURNING id) INSERT INTO user_scopes (user_id, scope, entity_type, entity_id) SELECT '<member id>', 'read', 'organization', id FROM made;")`. As `member`, `page.goto(ui + "/organizations?size=25")` fires `expect_rpc(page, "ListUserOrgs", lambda body: body.get("pageSize") == 25)` with no `includeTotalCount` in the body. 25 rows and `1–25 of 27` show. `page.get_by_role("button", name="Next page", exact=True)` fires a request with `pageToken`, shows 2 rows, `26–27 of 27` and `Page 2`, and is then disabled. URL gets `pages=`. `Previous page` returns to 25 rows.
- **Invite.** `page.goto(path + "?invite=1")`. Fill `page.get_by_role("textbox", name="Emails")` with `invite@acme.test`. In group `Role`, `Member` has `aria-pressed="true"`; press `Admin`. Click `Send invite`. `Copy link` shows. Click it and read `copied_text(page)`. Read back: `call(state, "loco.org.v1.OrgService/ListInvitations", {"orgId": org})["invitations"][0]` has `role == "ORG_ROLE_ADMIN"` and `link` equal to the copied text. Click `Done`. The row for the email shows `Invited` and `Admin`.
- **Expired invite.** `sql(state, f"UPDATE invitations SET expires_at = NOW() - INTERVAL '1 hour' WHERE id = {evidence.sql_literal(id)};")` and `page.reload()`. The row shows `Expired`. `Actions for invite to invite@acme.test`, menuitem `Send a new invite`. Toast `Sent invite to invite@acme.test` and the row shows `Invited`. Menuitem `Copy invite link` copies the same link.
- **Proof.** `page.screenshot(path=out / "org-access-team.png")` after the role change, `page.screenshot(path=out / "org-access-drawer.png")` with the drawer open, `page.screenshot(path=out / "org-access-invite.png")` with the invited row. `out` is `tests/ui/out/verify/org-access`.

## Gotchas

- The signed-in user's own role button is disabled. The journey demotes the owner through the member's token (after the member was promoted) and must restore both roles.
- The suite opens sessions only for `owner` and `member`. `leaver` is only a row to remove.
- The suite counts `/GetScopes` requests and asserts the count is unchanged after drawer edits and a role change.
- Filtering by a workspace reorders each row's workspace chips. Assert with `+1 more`, not a fixed order.
- Organizations paging needs 26 extra memberships made with SQL. The first page request must not ask for a total count.
- Created organizations are deleted through `OrgService/DeleteOrg` at the end of each step. Do the same so later list and paging counts stay correct.
- Copy buttons write to a stubbed clipboard. Use `copied_text(page)`, not the system clipboard.
