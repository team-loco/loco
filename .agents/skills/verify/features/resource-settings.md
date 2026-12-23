# Resource settings

A service's settings page lets its team rename it, change its image, start command, scaling, size, variables, deployment behaviour, observability, networking, health check and regions, and delete it. A change saves through one save bar and shows on reload and in the CLI.

## Sub-features

- `settings-rename` sets the display name shown in the page heading.
- `settings-save-bar` counts unsaved changes, blocks Save while a field is invalid, and discards changes on Discard.
- `settings-sections` edits image, scaling, size, health check and regions in the production environment.
- `settings-delete` removes the service from the Danger zone section.

## How to get to it (user POV)

- From a service's overview, choose `Resource settings`.
- Open `/org/<org>/wks/<workspace>/resource/<resource>?env=production&tab=settings&group=general`.
- Choose a section in the left list, such as `General` or `Health check`, to scroll to it.
- CLI: `loco resource status <slug> --output json` reads the stored service. `loco resource scale <slug>` changes scaling.

## Driving it with the tests/ui harness

Preconditions:

- An instance runs on `tests/ui/fixtures/deployment-history/scenario.json`, and the doctor commands succeed.
- `seed_settings_resource(state, "<prefix>")` from `tests/ui/settings_fixture.py` seeds a running service in `acme/shared` and returns its slug, its ID and its settings URL.

- **Open settings.** `page.goto(base + "?env=production&tab=settings&group=general")`. The `textbox` named `Name` inside `#set-general` holds the slug.
- **Rename.** `name_input.fill(label)`, then click `get_by_role("button", name="Save", exact=True)` inside `expect_rpc(page, "UpdateResource", lambda body: body.get("name") == label)`. The response is OK, `Saved <label>` shows, and `1 unsaved change` hides.
- **Reload.** `page.reload()`. The level-1 heading reads the new label.
- **Read back.** `sql(state, "SELECT name FROM resources WHERE id='<id>';")` returns the label. `loco resource status <slug> --output json` exits 0, and its output contains the label.
- **Proof.** `scripts/resource_settings.py` captures `resource-settings-before.png`, `resource-settings-saved.png`, `resource-settings-reloaded.png` and `resource-settings-cli.txt`.

## Gotchas

- Display names are unique within a workspace. A taken name makes Save show `Fix 1 field first`, and no RPC fires. Use a per-run label.
- The rename changes the display name. The slug, which the CLI addresses the service by, stays the same.
- `tests/ui/settings_ui.py` and `tests/ui/settings_data_ui.py` cover the other sections. Copy their selectors from there.
