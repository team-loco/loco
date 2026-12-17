package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
)

func (f *fixture) prepareSchema(ctx context.Context, databaseURL string) (result error) {
	ctx, cancel := context.WithTimeout(ctx, gatewayReadyTimeout)
	defer cancel()
	database, err := url.Parse(databaseURL)
	if err != nil {
		return err
	}
	forward, err := forwardHost(ctx, "127.0.0.1:0", fixtureNamespace, "service/postgres", database.Port())
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, stopForward(forward, "database")) }()
	database.Host = forward.Addr().String()
	migrate := exec.CommandContext(ctx, "goose", "-dir", filepath.Join(f.root, "api", "migrations"), "up")
	migrate.Env = append(os.Environ(), "GOOSE_DRIVER=postgres", "GOOSE_DBSTRING="+database.String())
	if output, migrateErr := migrate.CombinedOutput(); migrateErr != nil {
		return fmt.Errorf("initialize fixture database schema: %w; output: %s", migrateErr, output)
	}
	// A removed cluster gives the fixture region a cluster, so the baseline CLI's --region joins it.
	if _, err = kubectl(ctx, "-n", fixtureNamespace, "exec", "deploy/postgres", "--",
		"psql", databaseURL, "-v", "ON_ERROR_STOP=1", "-c",
		"INSERT INTO regions (code) VALUES ('"+fixtureRegion+"') ON CONFLICT DO NOTHING; "+
			"INSERT INTO clusters (name, region, provider, is_active, is_default, removed_at) "+
			"VALUES ('region-seed', '"+fixtureRegion+"', 'kubernetes', false, false, NOW())"); err != nil {
		return fmt.Errorf("seed fixture region: %w", err)
	}
	return nil
}
