package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/logquery"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	workspaceColumn   = "WorkspaceId"
	environmentColumn = "EnvironmentId"
	resourceColumn    = "ResourceId"
	pageLookahead     = 1
)

var ErrInvalidLogCursor = errors.New("invalid log cursor")

// LogNames resolves the names a log query's fields take to what the log rows record.
type LogNames struct {
	// Resources are the resources resource values name.
	Resources []ResourceName
}

// LogQuery selects the log rows of a scope that match Filter, a parsed log query.
type LogQuery struct {
	WorkspaceID   string
	EnvironmentID string
	ResourceIDs   []string
	// BucketNames maps the buckets among ResourceIDs to their S3 names, one per environment that
	// holds the bucket: the gateway files a bucket's records with no workspace and the name as their
	// resource.
	BucketNames map[string][]string
	Start       time.Time
	End         time.Time
	Filter      logquery.Expr
	Names       LogNames
	Limit       int32
	Cursor      string
	Order       observabilityv1.LogOrder
	// CountMatches sets the response's total_count.
	CountMatches bool
}

type logPage struct {
	entries    []*observabilityv1.LogEntry
	nextCursor string
	positions  []partPosition
}

func (c *Client) QueryLogs(ctx context.Context, q LogQuery) (*observabilityv1.QueryLogsResponse, error) {
	query, args, err := buildLogPageQuery(q, c.queryTimeout)
	if err != nil {
		return nil, err
	}
	slog.DebugContext(ctx, "executing log query", "query", query)
	response := &observabilityv1.QueryLogsResponse{}
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		page, err := c.queryLogPage(groupCtx, "QueryLogs", query, args, q)
		response.Entries, response.NextPageToken = page.entries, page.nextCursor
		return err
	})
	if q.CountMatches {
		group.Go(func() (err error) {
			response.TotalCount, err = c.countLogs(groupCtx, q)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return response, nil
}

func (c *Client) countLogs(ctx context.Context, q LogQuery) (int64, error) {
	b := &positionalBinder{}
	where := logFilters(q, b)
	where = append(where, "Timestamp <= fromUnixTimestamp64Nano("+b.num(q.End.UnixNano())+")")
	query := "SELECT count() FROM otel_logs WHERE " + strings.Join(where, " AND ") +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	var total uint64
	if err := c.scanRow(ctx, "CountLogs", query, b.args, &total); err != nil {
		return 0, fmt.Errorf("count matching logs: %w", err)
	}
	return int64(total), nil
}

func (c *Client) queryLogPage(
	ctx context.Context,
	summary, query string,
	args []any,
	q LogQuery,
) (logPage, error) {
	rows, err := c.query(ctx, summary, query, args...)
	if err != nil {
		return logPage{}, fmt.Errorf("clickhouse query: %w", err)
	}
	defer rows.Close()

	var entries []*observabilityv1.LogEntry
	var positions []partPosition

	for rows.Next() {
		var (
			ts            time.Time
			level         uint8
			body          string
			resourceID    string
			traceID       string
			spanID        string
			resourceAttrs map[string]string
			logAttrs      map[string]string
			scopeName     string
			scopeVersion  string
			blockNumber   uint64
			blockOffset   uint64
			partitionID   string
		)

		if err := rows.Scan(
			&ts,
			&level,
			&body,
			&resourceID,
			&traceID,
			&spanID,
			&resourceAttrs,
			&logAttrs,
			&scopeName,
			&scopeVersion,
			&blockNumber,
			&blockOffset,
			&partitionID,
		); err != nil {
			return logPage{}, fmt.Errorf("scan row: %w", err)
		}

		positions = append(
			positions,
			partPosition{timestamp: ts, blockNumber: blockNumber, blockOffset: blockOffset, partitionID: partitionID},
		)
		entries = append(entries, &observabilityv1.LogEntry{
			Timestamp:          timestamppb.New(ts),
			Level:              observabilityv1.LogLevel(level),
			Body:               body,
			ResourceId:         q.resourceID(resourceID),
			TraceId:            traceID,
			SpanId:             spanID,
			ResourceAttributes: resourceAttrs,
			LogAttributes:      logAttrs,
			ScopeName:          scopeName,
			ScopeVersion:       scopeVersion,
		})
	}
	if err := rows.Err(); err != nil {
		return logPage{}, fmt.Errorf("rows iteration: %w", err)
	}

	page := logPage{entries: entries, positions: positions}
	if int32(len(entries)) > q.Limit {
		page.entries = entries[:q.Limit]
		page.positions = positions[:q.Limit]
		page.nextCursor = positions[q.Limit-1].encode()
	}
	return page, nil
}

var logSelect = "SELECT Timestamp, " + levelColumn + ", Body, " + resourceColumn + ", TraceId, SpanId, " +
	"ResourceAttributes, LogAttributes, ScopeName, ScopeVersion, " +
	"_block_number, _block_offset, _partition_id FROM otel_logs"

type binder interface {
	str(value string) string
	num(value int64) string
	float(value float64) string
}

type positionalBinder struct{ args []any }

func (b *positionalBinder) add(value any) string {
	b.args = append(b.args, value)
	return "?"
}

func (b *positionalBinder) str(value string) string { return b.add(value) }

func (b *positionalBinder) num(value int64) string { return b.add(value) }

func (b *positionalBinder) float(value float64) string { return b.add(value) }

func buildLogPageQuery(q LogQuery, queryTimeout time.Duration) (string, []any, error) {
	b := &positionalBinder{}
	whereParts := logFilters(q, b)
	whereParts = append(whereParts, "Timestamp <= fromUnixTimestamp64Nano("+b.num(q.End.UnixNano())+")")

	if q.Cursor != "" {
		position, err := decodePartPosition(q.Cursor)
		if err != nil {
			return "", nil, ErrInvalidLogCursor
		}
		comparison := "<"
		if q.Order == observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST {
			comparison = ">"
		}
		whereParts = append(
			whereParts,
			fmt.Sprintf(
				"%s %s (fromUnixTimestamp64Nano(%s), %s, %s)",
				partPositionColumns,
				comparison,
				b.num(position.timestamp.UnixNano()),
				b.add(position.blockNumber),
				b.add(position.blockOffset),
			),
		)
	}

	order := "ORDER BY Timestamp DESC, _block_number DESC, _block_offset DESC"
	if q.Order == observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST {
		order = "ORDER BY Timestamp ASC, _block_number ASC, _block_offset ASC"
	}

	query := strings.Join([]string{
		logSelect,
		"WHERE " + strings.Join(whereParts, " AND "),
		order,
		"LIMIT " + b.num(int64(q.Limit)+pageLookahead),
		fmt.Sprintf("SETTINGS max_execution_time = %d", int(queryTimeout.Seconds())),
	}, " ")
	return query, b.args, nil
}

func logFilters(q LogQuery, b binder) []string {
	whereParts := logScope(q, b)
	if q.Filter != nil {
		whereParts = append(whereParts, logFilterSQL(q.Filter, q.Names, b))
	}
	// container stdout rows of a replica that exported OTLP log rows repeat what its SDK exported; a
	// job run's stdout stays, since its SDK can exit before exporting its last lines. A replica name
	// is unique only within its resource.
	exporters := append(logScope(q, b), "LogIOStream = ''", "Replica != ''", "RunId = ''")
	return append(whereParts, "NOT (LogIOStream = 'stdout' AND has((SELECT groupUniqArray((ResourceId, Replica)) "+
		"FROM otel_logs WHERE "+strings.Join(exporters, " AND ")+"), (ResourceId, Replica)))")
}

// logScope selects the rows of q's workspace, environment and resources from q.Start onward.
func logScope(q LogQuery, b binder) []string {
	scopes := tenancyScopes(q.WorkspaceID, q.EnvironmentID, q.ResourceIDs, q.BucketNames)
	return []string{tenancyWhere(scopes, b), "Timestamp >= fromUnixTimestamp64Nano(" + b.num(q.Start.UnixNano()) + ")"}
}

// resourceID is the resource a row's ResourceId names: a bucket's name maps back to its ID.
func (q LogQuery) resourceID(stored string) string {
	if id, ok := bucketResources(q.BucketNames)[stored]; ok {
		return id
	}
	return stored
}

func columnIn(column string, values []string, b binder) string {
	placeholders := make([]string, len(values))
	for i, value := range values {
		placeholders[i] = b.str(value)
	}
	return column + " IN (" + strings.Join(placeholders, ",") + ")"
}
