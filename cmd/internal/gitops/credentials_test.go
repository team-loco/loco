package gitops

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type credentialObject struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	StringData map[string]string `json:"stringData"`
}

// initCredentials runs Init and returns the objects of its credential files, keyed by
// kind/namespace/name.
func initCredentials(t *testing.T) map[string]credentialObject {
	t.Helper()
	options := testOptions(t, "DATABASE_URL=postgres://fixture\n")
	if err := Init(options); err != nil {
		t.Fatal(err)
	}
	if err := fs.WalkDir(os.DirFS(options.Output), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, err := os.ReadFile(filepath.Join(options.Output, path))
		if strings.Contains(string(data), "example-") {
			t.Errorf("%s keeps an example credential", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(options.Output, "clusters", controlPlaneCluster, "config")
	var kustomization struct {
		Resources []string `json:"resources"`
	}
	readValues(t, filepath.Join(config, "kustomization.yaml"), &kustomization)
	objects := map[string]credentialObject{}
	for _, name := range []string{
		"clickhouse-credentials.yaml", "collector-namespaces.yaml", "system-ingest-token.yaml",
	} {
		if !slices.Contains(kustomization.Resources, name) {
			t.Errorf("kustomization.yaml lists %v, without %s", kustomization.Resources, name)
		}
		path := filepath.Join(config, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s has mode %v, want 0600", name, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for document := range strings.SplitSeq(string(data), "---\n") {
			var object credentialObject
			if err = yaml.Unmarshal([]byte(document), &object); err != nil {
				t.Fatal(err)
			}
			objects[object.Kind+"/"+object.Metadata.Namespace+"/"+object.Metadata.Name] = object
		}
	}
	return objects
}

func TestInitCredentialsMatchTheControlPlaneChart(t *testing.T) {
	t.Parallel()
	var chart struct {
		ClickHouse struct {
			FullnameOverride string `json:"fullnameOverride"`
			Operator         struct {
				FullnameOverride string `json:"fullnameOverride"`
				Secret           struct {
					Username string `json:"username"`
				} `json:"secret"`
			} `json:"operator"`
			ClickHouse struct {
				Users []struct {
					Name   string `json:"name"`
					Secret string `json:"password_secret_name"`
				} `json:"users"`
			} `json:"clickhouse"`
		} `json:"clickhouse"`
		NodeCollector struct {
			Namespace string `json:"namespaceOverride"`
		} `json:"nodeCollector"`
		ClusterCollector struct {
			Namespace string `json:"namespaceOverride"`
		} `json:"clusterCollector"`
	}
	readValues(t, filepath.Join("..", "..", "..", "charts", "loco-control-plane", "values.yaml"), &chart)
	objects := initCredentials(t)
	hexCredential := regexp.MustCompile(`^[0-9a-f]{64}$`)
	credentials := map[string]bool{}

	operator := objects["Secret/loco-system/"+chart.ClickHouse.Operator.FullnameOverride].StringData
	if operator["username"] != chart.ClickHouse.Operator.Secret.Username {
		t.Errorf("operator username is %q, want %q", operator["username"], chart.ClickHouse.Operator.Secret.Username)
	}
	credentials[operator["password"]] = true
	for _, user := range chart.ClickHouse.ClickHouse.Users {
		secret := objects["Secret/loco-system/"+user.Secret].StringData
		want := fmt.Sprintf("clickhouse://%s:%s@clickhouse-%s.loco-system.svc:9000",
			user.Name, secret["password"], chart.ClickHouse.FullnameOverride)
		if secret["url"] != want {
			t.Errorf("Secret %s has a url that does not match its user, password and server", user.Secret)
		}
		credentials[secret["password"]] = true
	}

	token := objects["Secret/loco-system/loco-control-plane-system-ingest-token"].StringData["token"]
	credentials[token] = true
	for name, podSecurity := range map[string]string{
		chart.NodeCollector.Namespace:    "privileged",
		chart.ClusterCollector.Namespace: "restricted",
	} {
		metadata := objects["Namespace//"+name].Metadata
		if metadata.Annotations["kustomize.toolkit.fluxcd.io/prune"] != "disabled" {
			t.Errorf("Flux prunes Namespace %s and its queue volumes when the file is removed", name)
		}
		labels := metadata.Labels
		if labels["pod-security.kubernetes.io/enforce"] != podSecurity ||
			labels["pod-security.kubernetes.io/enforce-version"] != "latest" {
			t.Errorf("Namespace %s has labels %v, want Pod Security %s", name, labels, podSecurity)
		}
		if objects["Secret/"+name+"/loco-control-plane-system-ingest-token"].StringData["token"] != token {
			t.Errorf("Namespace %s holds a different system ingest token", name)
		}
	}

	if want := len(chart.ClickHouse.ClickHouse.Users) + 2; len(credentials) != want {
		t.Errorf("found %d distinct credentials, want %d", len(credentials), want)
	}
	for credential := range credentials {
		if !hexCredential.MatchString(credential) {
			t.Error("a credential is not 64 hex characters")
		}
	}
}
