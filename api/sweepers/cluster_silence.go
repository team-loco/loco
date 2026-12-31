package sweepers

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/tracespan"
)

const (
	clusterSilenceSweepSpan = "cluster_silence.sweep"
	clustersSilencedAttr    = "loco.sweep.clusters_silenced"
)

// ClusterSilenceSweeper records cluster.silent once for a cluster whose last heartbeat, or whose agent's join when it
// has sent none, is older than silentAfter.
// The heartbeat that ends the silence records cluster.recovered.
type ClusterSilenceSweeper struct {
	db          *pgxpool.Pool
	silentAfter time.Duration
}

func NewClusterSilenceSweeper(db *pgxpool.Pool, silentAfter time.Duration) *ClusterSilenceSweeper {
	return &ClusterSilenceSweeper{db: db, silentAfter: silentAfter}
}

// Run sweeps once in a span.
func (s *ClusterSilenceSweeper) Run(ctx context.Context) error {
	ctx, span := tracing.Start(ctx, clusterSilenceSweepSpan)
	silenced, err := s.Sweep(ctx)
	span.SetAttributes(attribute.Int(clustersSilencedAttr, silenced))
	tracespan.End(span, err)
	return err
}

// Sweep records cluster.silent for each cluster it newly finds silent and returns how many. Replicas may sweep
// at once: the conditional write of silent_since lets exactly one of them record each silence.
func (s *ClusterSilenceSweeper) Sweep(ctx context.Context) (int, error) {
	var silenced int
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		marked, err := q.MarkSilentClusters(ctx, s.silentAfter.Seconds())
		if err != nil {
			return fmt.Errorf("mark silent clusters: %w", err)
		}
		for _, c := range marked {
			err = events.Observe(ctx, q, events.Observation{
				Type:        events.ClusterSilent,
				Producer:    &scheduler,
				SubjectType: events.SubjectCluster,
				SubjectID:   new(c.ID),
				Data:        map[string]any{events.FieldName: c.Name, events.FieldRegion: c.Region},
			})
			if err != nil {
				return fmt.Errorf("record cluster.silent for cluster %s: %w", c.ID, err)
			}
		}
		silenced = len(marked)
		return nil
	})
	return silenced, err
}
