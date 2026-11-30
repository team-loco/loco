package clickhouse

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// CheckStorage executes a query: the native protocol's ping can succeed while queries are rejected.
func (c *Client) CheckStorage(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	var value uint8
	if err := c.conn.QueryRow(ctx, "SELECT 1 SETTINGS max_threads = 1").Scan(&value); err != nil {
		return fmt.Errorf("check telemetry storage: %w", err)
	}
	return nil
}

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
