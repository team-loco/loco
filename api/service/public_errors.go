package service

const (
	publicSourceTooLarge       = "source exceeds the upload size limit"
	publicInvalidBuildID       = "invalid build_id"
	publicInvalidLocofile      = "invalid loco.yaml"
	publicInvalidPageToken     = "invalid page_token"
	publicInvalidRequest       = "invalid request"
	publicInvalidScopeEntityID = "invalid scope entity id"
	publicInvalidUserID        = "invalid user id"
	publicInvalidWorkspaceID   = "invalid workspace_id"
	publicPermissionDenied     = "permission denied"
	publicElevationRequired    = "permission denied: elevate your system role to reach this organization's data " +
		"(locoadm elevate, or System in the dashboard)"
	publicRequestFailed   = "request failed"
	publicSessionRequired = "this action requires a signed-in session"
	publicUnauthorized    = "unauthorized"
)
