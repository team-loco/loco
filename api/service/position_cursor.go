package service

import (
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	defaultPageSize = 50
	maxPageSize     = 200
)

var errPositionCursor = errors.New("invalid page cursor")

type positionCursor struct {
	ID        *string
	CreatedAt *time.Time
}

func encodePositionCursor(id uuid.UUID, createdAt time.Time) string {
	position := "v1|" + createdAt.UTC().Format(time.RFC3339Nano) + "|" + id.String()
	return base64.URLEncoding.EncodeToString([]byte(position))
}

// trimPage cuts rows fetched with pageSize+1 to the page; the token is empty on the last page.
func trimPage[T any](rows []T, pageSize int32, position func(T) (uuid.UUID, time.Time)) ([]T, string) {
	if len(rows) <= int(pageSize) {
		return rows, ""
	}
	rows = rows[:pageSize]
	id, createdAt := position(rows[len(rows)-1])
	return rows, encodePositionCursor(id, createdAt)
}

func decodePositionCursor(token string) (positionCursor, error) {
	if token == "" {
		return positionCursor{}, nil
	}
	decoded, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return positionCursor{}, errPositionCursor
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 3 || parts[0] != "v1" {
		return positionCursor{}, errPositionCursor
	}
	createdAt, err := time.Parse(time.RFC3339Nano, parts[1])
	if err != nil || createdAt.Year() < 1 {
		return positionCursor{}, errPositionCursor
	}
	id, err := uuid.Parse(parts[2])
	if err != nil {
		return positionCursor{}, errPositionCursor
	}
	return positionCursor{ID: new(id.String()), CreatedAt: new(createdAt)}, nil
}

func normalizePageSize(pageSize int32) int32 {
	if pageSize == 0 {
		return defaultPageSize
	}
	return min(pageSize, maxPageSize)
}

// sortDirection is the SQL direction of a list and the operator that finds the rows after its cursor.
func sortDirection(descending bool) (direction, compare string) {
	if descending {
		return "DESC", "<"
	}
	return "ASC", ">"
}
