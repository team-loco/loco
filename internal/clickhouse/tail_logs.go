package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

type TailLogPage struct {
	TailPage
	Entries []*observabilityv1.LogEntry
}

// QueryTailLogPage reads the next page of q's rows the cursor has not delivered, from the cursor's
// start.
func (c *Client) QueryTailLogPage(ctx context.Context, q LogQuery, cursor *TailCursor) (TailLogPage, error) {
	q.Start = cursor.Start
	query, parameters, err := buildTailLogQuery(q, c.queryTimeout, cursor)
	if err != nil {
		return TailLogPage{}, err
	}
	ctx = ch.Context(ctx, ch.WithParameters(parameters))
	page, err := c.queryLogPage(ctx, "QueryTailLogs", query, nil, q.Limit)
	if err != nil {
		return TailLogPage{}, err
	}
	return TailLogPage{More: page.nextCursor != "", positions: page.positions, Entries: page.entries}, nil
}

func buildTailLogQuery(q LogQuery, queryTimeout time.Duration, cursor *TailCursor) (string, ch.Parameters, error) {
	b, err := cursor.binder()
	if err != nil {
		return "", nil, err
	}
	whereParts := append(logFilters(q, b), tailNotDelivered)
	query := strings.Join([]string{
		tailWith + logSelect,
		tailJoin,
		"WHERE " + strings.Join(whereParts, " AND "),
		tailOrder,
		"LIMIT " + b.num(int64(q.Limit)+pageLookahead),
		fmt.Sprintf("SETTINGS max_execution_time = %d, join_algorithm = 'hash'", int(queryTimeout.Seconds())),
	}, " ")
	return query, b.parameters, nil
}
