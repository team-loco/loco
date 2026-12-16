// Package webhookstest seeds webhooks for tests that deliver to them.
package webhookstest

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/webhooks"
)

// Webhook is an installation webhook seeded for delivery tests.
type Webhook struct {
	URL        string
	Secret     string
	EventTypes []string
}

// SeedInstallWebhooks creates synthetic receivers without recording setup as an audited API action.
func SeedInstallWebhooks(ctx context.Context, pool *pgxpool.Pool, provider secretkeys.Provider, hooks []Webhook) error {
	for _, hook := range hooks {
		id := uuid.Must(uuid.NewV7())
		key, sealed, err := webhooks.SealSecretWithNewKey(ctx, provider, id, hook.Secret)
		if err != nil {
			return err
		}
		types := hook.EventTypes
		if types == nil {
			types = []string{}
		}
		_, err = genDb.New(pool).CreateWebhook(ctx, genDb.CreateWebhookParams{
			ID: id, Kind: genDb.WebhookKindInstall, Url: hook.URL, Provider: key.Provider,
			KekID: key.KeyID, WrappedDek: key.Bytes, Secret: sealed, EventTypes: types,
		})
		if err != nil {
			return fmt.Errorf("seed installation webhook: %w", err)
		}
	}
	return nil
}
