package clickhouse

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

type Client struct {
	conn         driver.Conn
	queryTimeout time.Duration
}

func NewClient(url string, database string, maxConns int, queryTimeout time.Duration) (*Client, error) {
	opts, err := clickhouse.ParseDSN(url)
	if err != nil {
		return nil, fmt.Errorf("parse clickhouse DSN: %w", err)
	}
	opts.Auth.Database = database
	opts.MaxOpenConns = maxConns
	opts.MaxIdleConns = maxConns/2 + 1

	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("open clickhouse connection: %w", err)
	}

	return &Client{conn: conn, queryTimeout: queryTimeout}, nil
}

func (c *Client) Conn() driver.Conn {
	return c.conn
}

func (c *Client) Close() {
	if err := c.conn.Close(); err != nil {
		slog.Error("failed to close clickhouse connection", "error", err)
	}
}

func (c *Client) queryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, c.queryTimeout,
		fmt.Errorf("ClickHouse query exceeded %s: %w", c.queryTimeout, context.DeadlineExceeded))
}
