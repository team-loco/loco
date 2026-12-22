package install

import "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

// Directory is the installation locoadm init writes for one cluster.
type Directory struct {
	// Name is the base name of the directory's path.
	Name string
	// Values holds the Helm values of each release, keyed by release name.
	Values map[string]map[string]any
	// Objects are the Namespaces and Secrets under secrets/.
	Objects []*unstructured.Unstructured
}

// ReadDirectory reads the values files and Secret manifests in path.
func ReadDirectory(_ string) (Directory, error) {
	return Directory{}, errNotImplemented
}
