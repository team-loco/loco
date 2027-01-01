package service

import (
	"context"

	"github.com/team-loco/loco/api/follow"
	genDb "github.com/team-loco/loco/api/gen/db"
)

type followRequest interface {
	GetPageToken() string
	GetAfterCursor() string
	GetFollowCursor() string
	GetIncludeTotalCount() bool
}

// checkNew finds the rows of scope saved since req's follow_cursor: a page of them, or up to the count limit
// when the request wants a count. The caller has authorized scope, and the cursor only narrows it.
func checkNew(
	ctx context.Context,
	db genDb.DBTX,
	req followRequest,
	scope follow.Scope,
	pageSize int32,
) (follow.Next, error) {
	if req.GetPageToken() != "" {
		return follow.Next{}, fieldError("follow_cursor", "set page_token or follow_cursor, not both", "")
	}
	// The cursor would pass a row the publisher has yet to number, which after_cursor leaves out.
	if req.GetAfterCursor() != "" {
		return follow.Next{}, fieldError("follow_cursor", "set after_cursor or follow_cursor, not both", "")
	}
	cursor, err := follow.Decode(req.GetFollowCursor())
	if err != nil {
		return follow.Next{}, fieldError("follow_cursor", "invalid follow cursor", "")
	}
	limit := pageSize
	if req.GetIncludeTotalCount() {
		limit = totalCountCap + 1
	}
	return cursor.After(ctx, db, scope, pageSize, limit)
}
