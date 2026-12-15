package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

// TailTracePage is one page of span rows a trace tail had not delivered, and the traces those rows
// show first: traces with no span the cursor delivered before.
type TailTracePage struct {
	TailPage
	TraceIDs []string
}

// QueryTailTracePage reads the next page of the scope's span rows the cursor has not delivered,
// from the cursor's start, and the traces they show first. It runs before Advance records the page.
func (c *Client) QueryTailTracePage(
	ctx context.Context,
	scope *observabilityv1.Scope,
	cursor *TailCursor,
	limit int32,
) (TailTracePage, error) {
	query, parameters, err := buildTailTraceQuery(scope, cursor, c.queryTimeout, limit)
	if err != nil {
		return TailTracePage{}, err
	}
	rows, err := c.query(ch.Context(ctx, ch.WithParameters(parameters)), "QueryTailTraces", query)
	if err != nil {
		return TailTracePage{}, fmt.Errorf("query tail spans: %w", err)
	}
	defer rows.Close()
	var page TailTracePage
	var candidates []string
	listed := map[string]bool{}
	for rows.Next() {
		var traceID, partitionID string
		var blockNumber, blockOffset uint64
		if scanErr := rows.Scan(&traceID, &blockNumber, &blockOffset, &partitionID); scanErr != nil {
			return TailTracePage{}, fmt.Errorf("scan tail span: %w", scanErr)
		}
		if len(page.positions) == int(limit) {
			page.More = true
			break
		}
		page.positions = append(page.positions, partPosition{
			partitionID: partitionID, blockNumber: blockNumber, blockOffset: blockOffset,
		})
		if !listed[traceID] {
			listed[traceID] = true
			candidates = append(candidates, traceID)
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return TailTracePage{}, fmt.Errorf("tail span rows: %w", rowsErr)
	}
	if len(candidates) == 0 {
		return page, nil
	}
	delivered, err := c.deliveredTraces(ctx, scope, cursor, candidates)
	if err != nil {
		return TailTracePage{}, err
	}
	for _, id := range candidates {
		if !delivered[id] {
			page.TraceIDs = append(page.TraceIDs, id)
		}
	}
	return page, nil
}

// deliveredTraces returns which of ids have a span the cursor delivered.
func (c *Client) deliveredTraces(
	ctx context.Context,
	scope *observabilityv1.Scope,
	cursor *TailCursor,
	ids []string,
) (map[string]bool, error) {
	b, err := cursor.binder()
	if err != nil {
		return nil, err
	}
	where := append(tailTraceSpans(scope, cursor.Start, b), columnIn("TraceId", ids, b),
		"NOT ("+tailNotDelivered+")")
	query := tailWith + "SELECT DISTINCT TraceId FROM otel_traces " + tailJoin +
		" WHERE " + strings.Join(where, " AND ") + tailTraceSettings(c.queryTimeout)
	rows, err := c.query(ch.Context(ctx, ch.WithParameters(b.parameters)), "QueryTailTracesDelivered", query)
	if err != nil {
		return nil, fmt.Errorf("query delivered traces: %w", err)
	}
	defer rows.Close()
	delivered := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan delivered trace: %w", err)
		}
		delivered[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("delivered trace rows: %w", err)
	}
	return delivered, nil
}

func buildTailTraceQuery(
	scope *observabilityv1.Scope,
	cursor *TailCursor,
	queryTimeout time.Duration,
	limit int32,
) (string, ch.Parameters, error) {
	b, err := cursor.binder()
	if err != nil {
		return "", nil, err
	}
	where := append(tailTraceSpans(scope, cursor.Start, b), tailNotDelivered)
	query := tailWith + "SELECT TraceId, _block_number, _block_offset, _partition_id FROM otel_traces " +
		tailJoin + " WHERE " + strings.Join(where, " AND ") + " " + tailOrder +
		" LIMIT " + b.num(int64(limit)+pageLookahead) + tailTraceSettings(queryTimeout)
	return query, b.parameters, nil
}

// tailTraceSpans selects the scope's spans that belong to a trace and are stamped from start on.
func tailTraceSpans(scope *observabilityv1.Scope, start time.Time, b binder) []string {
	return append(traceScope(scope, b), "TraceId != ''",
		"Timestamp >= fromUnixTimestamp64Nano("+b.num(start.UnixNano())+")")
}

func tailTraceSettings(queryTimeout time.Duration) string {
	return fmt.Sprintf(" SETTINGS max_execution_time = %d, join_algorithm = 'hash'", int(queryTimeout.Seconds()))
}
