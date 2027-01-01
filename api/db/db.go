package db

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	"github.com/team-loco/loco/api/follow"
)

const (
	statementTimeoutParam   = "statement_timeout"
	transactionTimeoutParam = "transaction_timeout"
	maxConnLifetime         = time.Hour
	maxConnLifetimeJitter   = 5 * time.Minute
	maxConnIdleTime         = 2 * time.Minute
	connectTimeout          = 5 * time.Second
	sqlcNamePrefix          = "-- name: "
)

var transactionTimeoutMillis = strconv.FormatInt(follow.TransactionTimeout.Milliseconds(), 10)

type Config struct {
	URL string
	// PoolAddress routes ordinary queries through a transaction pooler, using URL's credentials.
	PoolAddress string
	MaxConns    int32
	MinConns    int32
	// StatementTimeout applies unless URL sets statement_timeout itself.
	StatementTimeout time.Duration
}

// NewPool connects to config's database and records the pool's usage and query metrics on meters.
func NewPool(ctx context.Context, config Config, meters metric.MeterProvider) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(config.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse database config: %w", err)
	}

	cfg.ConnConfig.ConnectTimeout = connectTimeout
	var pooledTimeout int64
	if config.PoolAddress != "" {
		host, port, addressErr := net.SplitHostPort(config.PoolAddress)
		if addressErr != nil {
			return nil, fmt.Errorf("parse database pool address: %w", addressErr)
		}
		number, portErr := strconv.ParseUint(port, 10, 16)
		if portErr != nil {
			return nil, fmt.Errorf("invalid database pool address %q: %w", config.PoolAddress, portErr)
		}
		if number == 0 || host == "" {
			return nil, fmt.Errorf("invalid database pool address %q", config.PoolAddress)
		}
		// PgBouncer 1.26.1 cannot safely track different statement_timeout startup
		// values (upstream #1634). PostgreSQL owns the installation's pooled timeouts.
		pooledTimeout, err = configurePooledTimeouts(ctx, cfg.ConnConfig, config.StatementTimeout)
		if err != nil {
			return nil, err
		}

		cfg.ConnConfig.Host, cfg.ConnConfig.Port = host, uint16(number)
		if cfg.ConnConfig.TLSConfig != nil {
			cfg.ConnConfig.TLSConfig.ServerName = host
		}
		for _, fallback := range cfg.ConnConfig.Fallbacks {
			fallback.Host, fallback.Port = host, uint16(number)
			if fallback.TLSConfig != nil {
				fallback.TLSConfig.ServerName = host
			}
		}
	}
	cfg.MaxConns = config.MaxConns
	cfg.MinConns = config.MinConns
	cfg.MaxConnLifetime = maxConnLifetime
	cfg.MaxConnLifetimeJitter = maxConnLifetimeJitter
	cfg.MaxConnIdleTime = maxConnIdleTime
	if config.PoolAddress == "" {
		cfg.ConnConfig.RuntimeParams[transactionTimeoutParam] = transactionTimeoutMillis
		if _, ok := cfg.ConnConfig.RuntimeParams[statementTimeoutParam]; !ok {
			milliseconds := strconv.FormatInt(config.StatementTimeout.Milliseconds(), 10)
			cfg.ConnConfig.RuntimeParams[statementTimeoutParam] = milliseconds
		}
	}

	cfg.ConnConfig.Tracer = otelpgx.NewTracer(
		otelpgx.WithSpanNameCtxFunc(queryName),
		otelpgx.WithQuerySpanNamePrefix(),
		otelpgx.WithMeterProvider(meters),
	)

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create connection pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("failed to ping database: %w", err)
	}
	if config.PoolAddress != "" {
		var actual int64
		if err := pool.QueryRow(ctx,
			"SELECT setting::bigint FROM pg_settings WHERE name = 'statement_timeout'",
		).Scan(&actual); err != nil {
			pool.Close()
			return nil, fmt.Errorf("read pooled statement timeout: %w", err)
		}
		if actual != pooledTimeout {
			pool.Close()
			return nil, fmt.Errorf(
				"pooled statement_timeout is %dms, want %dms; recycle PgBouncer connections after changing the timeout",
				actual, pooledTimeout,
			)
		}
	}
	if err := otelpgx.RecordStats(pool, otelpgx.WithStatsMeterProvider(meters)); err != nil {
		pool.Close()
		return nil, fmt.Errorf("record pool stats: %w", err)
	}

	slog.Info("Database connection established")

	return pool, nil
}

// queryName names a statement after its sqlc query, such as CountWorkspaceContents.
func queryName(ctx context.Context, sql string) string {
	if rest, ok := strings.CutPrefix(sql, sqlcNamePrefix); ok {
		if name, _, found := strings.Cut(rest, " "); found {
			return name
		}
	}
	return otelpgx.SQLOperationName(ctx, sql)
}

// Named gives hand-built SQL the sqlc name prefix that queryName reads, ending the name with a space.
func Named(name, sql string) string {
	return sqlcNamePrefix + name + " \n" + sql
}

// NewSessionPool is reserved for session-scoped operations: migration locks, River's dedicated
// LISTEN connection, and lockHolders more connections that hold advisory locks across
// transactions. No connections are kept warm.
func NewSessionPool(ctx context.Context, config *pgx.ConnConfig, lockHolders int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(config.ConnString())
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig = config.Copy()
	cfg.ConnConfig.RuntimeParams[statementTimeoutParam] = "0"
	cfg.ConnConfig.RuntimeParams[transactionTimeoutParam] = "0"
	cfg.MaxConns = 2 + lockHolders
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = maxConnIdleTime
	return pgxpool.NewWithConfig(ctx, cfg)
}

// configurePooledTimeouts sets only this role's defaults in this database. Direct
// connections can still override them, including migrations that need no timeout.
// Connections PgBouncer already holds keep their transaction timeout until it recycles them.
func configurePooledTimeouts(ctx context.Context, cfg *pgx.ConnConfig, timeout time.Duration) (int64, error) {
	if _, ok := cfg.RuntimeParams[statementTimeoutParam]; !ok {
		cfg.RuntimeParams[statementTimeoutParam] = strconv.FormatInt(timeout.Milliseconds(), 10)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return 0, fmt.Errorf("connect directly to configure pooled timeout: %w", err)
	}
	defer conn.Close(ctx)
	var database string
	var milliseconds int64
	if err := conn.QueryRow(ctx,
		"SELECT current_database(), setting::bigint FROM pg_settings WHERE name = 'statement_timeout'",
	).Scan(&database, &milliseconds); err != nil {
		return 0, fmt.Errorf("read configured statement timeout: %w", err)
	}
	alterRole := "ALTER ROLE CURRENT_USER IN DATABASE " + pgx.Identifier{database}.Sanitize() + " SET "
	statement := alterRole + "statement_timeout = '" + strconv.FormatInt(milliseconds, 10) + "'"
	if _, err := conn.Exec(ctx, statement); err != nil {
		return 0, fmt.Errorf("configure pooled statement timeout: %w", err)
	}
	if _, err := conn.Exec(ctx, alterRole+"transaction_timeout = '"+transactionTimeoutMillis+"'"); err != nil {
		return 0, fmt.Errorf("configure pooled transaction timeout: %w", err)
	}
	delete(cfg.RuntimeParams, statementTimeoutParam)
	return milliseconds, nil
}
