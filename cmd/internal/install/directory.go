package install

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"helm.sh/helm/v4/pkg/chart/v2/loader"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	kindNamespace = "Namespace"
	kindSecret    = "Secret"
	yamlBuffer    = 4096
)

// Directory is the installation locoadm init writes for one cluster.
type Directory struct {
	// Name is the base name of the directory's path.
	Name string
	// Values holds the Helm values of each release, keyed by release name.
	Values map[string]map[string]any
	// Objects are the Namespaces and Secrets under secrets/.
	Objects []*unstructured.Unstructured
	// placeholders names each file and key under secrets/ that still holds a placeholder, and which one.
	placeholders []string
}

// ReadDirectory reads the values files and Secret manifests in path.
func ReadDirectory(path string) (Directory, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Directory{}, err
	}
	directory := Directory{Name: filepath.Base(absolute), Values: map[string]map[string]any{}}
	files, err := yamlFiles(path)
	if err != nil {
		return Directory{}, err
	}
	for _, file := range files {
		release := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
		if _, ok := platformrelease.Lookup(release); !ok {
			return Directory{}, fmt.Errorf("read %s: no chart Loco installs has that name", file)
		}
		if directory.Values[release] != nil {
			return Directory{}, fmt.Errorf("read %s: the directory has two values files for %s", file, release)
		}
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			return Directory{}, readErr
		}
		values, valuesErr := loader.LoadValues(bytes.NewReader(data))
		if valuesErr != nil {
			return Directory{}, fmt.Errorf("read %s: %w", file, valuesErr)
		}
		directory.Values[release] = values
	}
	if directory.Values[ControlPlane] == nil && directory.Values[Worker] == nil {
		return Directory{}, fmt.Errorf(
			"read %s: it has neither %s.yaml nor %s.yaml; write one with locoadm init",
			path,
			ControlPlane,
			Worker,
		)
	}
	secrets, err := yamlFiles(filepath.Join(path, "secrets"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Directory{}, err
	}
	for _, file := range secrets {
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			return Directory{}, readErr
		}
		objects, placeholders, objectsErr := secretObjects(data)
		if objectsErr != nil {
			return Directory{}, fmt.Errorf("read %s: %w", file, objectsErr)
		}
		directory.Objects = append(directory.Objects, objects...)
		for _, placeholder := range placeholders {
			directory.placeholders = append(directory.placeholders, "secrets/"+filepath.Base(file)+": "+placeholder)
		}
	}
	return directory, nil
}

func yamlFiles(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		extension := filepath.Ext(entry.Name())
		if isYAML := extension == ".yaml" || extension == ".yml"; isYAML && !entry.IsDir() {
			files = append(files, filepath.Join(path, entry.Name()))
		}
	}
	return files, nil
}

// secretObjects decodes Namespaces and Secrets, and names the placeholders the Secrets hold. Its errors leave out the
// decoder's own, which quote the file.
func secretObjects(data []byte) ([]*unstructured.Unstructured, []string, error) {
	objects, err := decodeObjects(data)
	if err != nil {
		return nil, nil, errors.New("the file is not valid Kubernetes YAML")
	}
	var placeholders []string
	for _, object := range objects {
		core, kind := object.GetAPIVersion() == "v1", object.GetKind()
		applied := core && (kind == kindNamespace || kind == kindSecret)
		switch {
		case !applied:
			return nil, nil, fmt.Errorf("%s %s is neither a Namespace nor a Secret", object.GetKind(), object.GetName())
		case object.GetName() == "":
			return nil, nil, fmt.Errorf("a %s has no name", object.GetKind())
		case object.GetKind() == kindNamespace:
			continue
		case object.GetNamespace() == "":
			return nil, nil, fmt.Errorf("the Secret %s has no namespace", object.GetName())
		}
		secret, secretErr := secretOf(object)
		if secretErr != nil {
			return nil, nil, secretErr
		}
		placeholders = append(placeholders, secretPlaceholders(secret)...)
	}
	return objects, placeholders, nil
}

func decodeObjects(data []byte) ([]*unstructured.Unstructured, error) {
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), yamlBuffer)
	var objects []*unstructured.Unstructured
	for {
		content := map[string]any{}
		err := decoder.Decode(&content)
		if errors.Is(err, io.EOF) {
			return objects, nil
		}
		if err != nil {
			return nil, err
		}
		if len(content) > 0 {
			objects = append(objects, &unstructured.Unstructured{Object: content})
		}
	}
}

// secretOf returns the Secret as the API server stores it, with stringData merged into data.
func secretOf(object *unstructured.Unstructured) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	if err := fromUnstructured(object.Object, secret); err != nil {
		return nil, fmt.Errorf("the Secret %s/%s has invalid fields", object.GetNamespace(), object.GetName())
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	for key, value := range secret.StringData {
		secret.Data[key] = []byte(value)
	}
	secret.StringData = nil
	if secret.Type == "" {
		secret.Type = corev1.SecretTypeOpaque
	}
	return secret, nil
}

func fromUnstructured(content map[string]any, into any) error {
	return runtime.DefaultUnstructuredConverter.FromUnstructured(content, into)
}
