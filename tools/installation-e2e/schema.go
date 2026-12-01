package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func (f *fixture) prepareSchema(ctx context.Context, databaseURL string) (result error) {
	ctx, cancel := context.WithTimeout(ctx, gatewayReadyTimeout)
	defer cancel()
	database, err := url.Parse(databaseURL)
	if err != nil {
		return err
	}
	forward := exec.CommandContext(ctx, "kubectl", "-n", fixtureNamespace,
		"port-forward", "service/postgres", ":"+database.Port(), "--address=127.0.0.1")
	stdout, err := forward.StdoutPipe()
	if err != nil {
		return err
	}
	var diagnostic boundedOutput
	forward.Stderr = &diagnostic
	if err = forward.Start(); err != nil {
		return err
	}
	defer func() {
		result = errors.Join(result, stopProcess(forward))
		if result != nil && len(diagnostic.Bytes()) > 0 {
			result = fmt.Errorf("%w; database port-forward stderr: %s", result, diagnostic.Bytes())
		}
	}()
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		return errors.New("database port-forward did not start")
	}
	address, ok := strings.CutPrefix(scanner.Text(), "Forwarding from ")
	address, _, found := strings.Cut(address, " -> ")
	if !ok || !found {
		return errors.New("unexpected database port-forward response")
	}
	database.Host = address
	migrate := exec.CommandContext(ctx, "goose", "-dir", filepath.Join(f.root, "api", "migrations"), "up")
	migrate.Env = append(os.Environ(), "GOOSE_DRIVER=postgres", "GOOSE_DBSTRING="+database.String())
	if output, migrateErr := migrate.CombinedOutput(); migrateErr != nil {
		return fmt.Errorf("initialize fixture database schema: %w; output: %s", migrateErr, output)
	}
	// A removed cluster gives the fixture region a cluster, so the baseline CLI's --region joins it.
	if _, err = kubectl(ctx, "-n", fixtureNamespace, "exec", "deploy/postgres", "--",
		"psql", databaseURL, "-v", "ON_ERROR_STOP=1", "-c",
		"WITH seed_region AS (INSERT INTO regions (code) VALUES ('"+fixtureRegion+"') ON CONFLICT DO NOTHING) "+
			"INSERT INTO clusters (name, region, provider, is_active, is_default, removed_at) "+
			"VALUES ('region-seed', '"+fixtureRegion+"', 'kubernetes', false, false, NOW())"); err != nil {
		return fmt.Errorf("seed fixture region: %w", err)
	}
	return nil
}
