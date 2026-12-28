package clickhouse

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/logquery"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// These caps, which the proto documents, keep a page of log lines under the 4 MiB an RPC client reads. A line
// over maxLogLineBytes is cut, so every page holds at least one line.
const (
	maxLogPageBytes = 3 << 20
	maxLogLineBytes = 2 << 20
	cutLogBodyBytes = 1 << 20
	cutLineNotice   = "… [This line is over 2 MiB, so its attributes, its scope and any message past 1 MiB are left out.]"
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
	query, b, err := buildLogPageQuery(q, c.queryTimeout)
	if err != nil {
		return nil, err
	}
	slog.DebugContext(ctx, "executing log query", "query", query)
	response := &observabilityv1.QueryLogsResponse{}
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		page, err := c.queryLogPage(b.context(groupCtx), "QueryLogs", query, q)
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
	b := newNamedBinder()
	where := logFilters(q, b)
	where = append(where, "Timestamp <= fromUnixTimestamp64Nano("+b.num(q.End.UnixNano())+")")
	query := "SELECT count() FROM otel_logs WHERE " + strings.Join(where, " AND ") +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	var total uint64
	if err := c.scanRow(b.context(ctx), "CountLogs", query, nil, &total); err != nil {
		return 0, fmt.Errorf("count matching logs: %w", err)
	}
	return int64(total), nil
}

func (c *Client) queryLogPage(
	ctx context.Context,
	summary, query string,
	q LogQuery,
) (logPage, error) {
	rows, err := c.query(ctx, summary, query)
	if err != nil {
		return logPage{}, fmt.Errorf("clickhouse query: %w", err)
	}
	defer rows.Close()

	var page logPage
	room := maxLogPageBytes
	// a bucket's rows name it, which maps back to its resource ID
	buckets := bucketResources(q.BucketNames)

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

		entry := &observabilityv1.LogEntry{
			Timestamp:          timestamppb.New(ts),
			Level:              observabilityv1.LogLevel(level),
			Body:               body,
			ResourceId:         cmp.Or(buckets[resourceID], resourceID),
			TraceId:            traceID,
			SpanId:             spanID,
			ResourceAttributes: resourceAttrs,
			LogAttributes:      logAttrs,
			ScopeName:          scopeName,
			ScopeVersion:       scopeVersion,
		}
		if proto.Size(entry) > maxLogLineBytes {
			cutLine(entry)
		}
		room -= 1 + protowire.SizeBytes(proto.Size(entry))
		if len(page.entries) == int(q.Limit) || room < 0 {
			page.nextCursor = page.positions[len(page.positions)-1].encode()
			break
		}
		page.entries = append(page.entries, entry)
		page.positions = append(
			page.positions,
			partPosition{timestamp: ts, blockNumber: blockNumber, blockOffset: blockOffset, partitionID: partitionID},
		)
	}
	if err := rows.Err(); err != nil {
		return logPage{}, fmt.Errorf("rows iteration: %w", err)
	}

	return page, nil
}

// cutLine keeps the start of a line's message, says so in it, and drops the other fields a sender can make large.
func cutLine(entry *observabilityv1.LogEntry) {
	if len(entry.GetBody()) > cutLogBodyBytes {
		// ToValidUTF8 drops a character the cut splits.
		entry.Body = strings.ToValidUTF8(entry.GetBody()[:cutLogBodyBytes], "")
	}
	entry.Body += cutLineNotice
	entry.ResourceAttributes, entry.LogAttributes = nil, nil
	entry.ScopeName, entry.ScopeVersion = "", ""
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

// namedBinder binds every value as a server-side query parameter, which the server reads apart
// from the query text, so a long list of bucket names stays under max_query_size.
type namedBinder struct{ parameters ch.Parameters }

func newNamedBinder() namedBinder { return namedBinder{parameters: ch.Parameters{}} }

func (b namedBinder) add(value, format string) string {
	name := fmt.Sprintf("arg_%d", len(b.parameters))
	b.parameters[name] = value
	return fmt.Sprintf(format, name)
}

// str escapes value as the server reads a String parameter: backslash starts an escape there.
func (b namedBinder) str(value string) string {
	return b.add(parameterEscaper.Replace(value), "{%s:String}")
}

var (
	parameterEscaper = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)
	// arrayItemEscaper escapes a string inside the quotes of an array literal.
	arrayItemEscaper = strings.NewReplacer(`\`, `\\`, "'", `\'`)
)

func (b namedBinder) strs(values []string) string {
	return b.add(arrayLiteral(values), "{%s:Array(String)}")
}

func (b namedBinder) float(value float64) string {
	return b.add(strconv.FormatFloat(value, 'g', -1, 64), "{%s:Float64}")
}

func (b namedBinder) num(value int64) string {
	return b.add(strconv.FormatInt(value, 10), "{%s:Int64}")
}

func (b namedBinder) uint(value uint64) string {
	return b.add(strconv.FormatUint(value, 10), "{%s:UInt64}")
}

// context carries the binder's parameters to the query run with them.
func (b namedBinder) context(ctx context.Context) context.Context {
	return ch.Context(ctx, ch.WithParameters(b.parameters))
}

// arrayLiteral is values as a ClickHouse Array(String) literal.
func arrayLiteral(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = "'" + arrayItemEscaper.Replace(value) + "'"
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

func buildLogPageQuery(q LogQuery, queryTimeout time.Duration) (string, namedBinder, error) {
	b := newNamedBinder()
	whereParts := logFilters(q, b)
	whereParts = append(whereParts, "Timestamp <= fromUnixTimestamp64Nano("+b.num(q.End.UnixNano())+")")

	if q.Cursor != "" {
		position, err := decodePartPosition(q.Cursor)
		if err != nil {
			return "", namedBinder{}, ErrInvalidLogCursor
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
				b.uint(position.blockNumber),
				b.uint(position.blockOffset),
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
	return query, b, nil
}

func logFilters(q LogQuery, b namedBinder) []string {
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
func logScope(q LogQuery, b namedBinder) []string {
	scopes := tenancyScopes(q.WorkspaceID, q.EnvironmentID, q.ResourceIDs, q.BucketNames)
	return []string{tenancyWhere(scopes, b), "Timestamp >= fromUnixTimestamp64Nano(" + b.num(q.Start.UnixNano()) + ")"}
}

func columnIn(column string, values []string, b binder) string {
	placeholders := make([]string, len(values))
	for i, value := range values {
		placeholders[i] = b.str(value)
	}
	return column + " IN (" + strings.Join(placeholders, ",") + ")"
}
