package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// render packages the Loco charts of the release in input.
func (t *tool) render(input, output string) error {
	if input == "" || output == "" {
		return errors.New("--manifest and --output are required")
	}
	data, err := os.ReadFile(input)
	if err != nil {
		return err
	}
	var manifest releaseManifest
	if decodeErr := json.Unmarshal(data, &manifest); decodeErr != nil {
		return decodeErr
	}
	packaged, err := t.packagedCharts(manifest)
	if err != nil {
		return err
	}
	for _, chart := range packaged {
		if writeErr := os.WriteFile(filepath.Join(output, chart.name+".tgz"), chart.data, 0o600); writeErr != nil {
			return writeErr
		}
	}
	return nil
}
