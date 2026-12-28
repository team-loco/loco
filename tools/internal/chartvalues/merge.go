// Package chartvalues edits Helm values files.
package chartvalues

import (
	"os"

	"sigs.k8s.io/yaml"
)

// Merge sets overrides in the values file at path. Maps merge key by key; any other value replaces the file's.
func Merge(path string, overrides []byte) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var base, values map[string]any
	if err = yaml.Unmarshal(data, &base); err != nil {
		return err
	}
	if err = yaml.Unmarshal(overrides, &values); err != nil {
		return err
	}
	merge(base, values)
	if data, err = yaml.Marshal(base); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func merge(base, overrides map[string]any) {
	for key, value := range overrides {
		nested, ok := value.(map[string]any)
		existing, exists := base[key].(map[string]any)
		if ok && exists {
			merge(existing, nested)
		} else {
			base[key] = value
		}
	}
}
