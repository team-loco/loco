package gitops

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"net/url"

	"sigs.k8s.io/yaml"
)

const controlPlaneNamespace = "loco-system"

// Names the loco-control-plane chart reads; its values.yaml and _helpers.tpl own them.
const (
	clickHouseOperatorSecret  = "loco-clickhouse-operator"
	clickHouseOperatorUser    = "loco_operator"
	clickHouseHost            = "clickhouse-loco-clickhouse." + controlPlaneNamespace + ".svc:9000"
	systemIngestSecret        = "loco-control-plane-system-ingest-token"
	nodeCollectorNamespace    = "loco-obs-control-plane"
	clusterCollectorNamespace = "loco-obs-control-plane-cluster"
)

// credentials generates the ClickHouse Secrets, and the system ingest token with the collector
// namespaces that hold its copies, as manifests keyed by file name.
func credentials() (map[string][]byte, error) {
	clickHouse, err := clickHouseSecrets()
	if err != nil {
		return nil, err
	}
	token, err := systemIngestToken()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"clickhouse-credentials.yaml": clickHouse,
		"system-ingest-token.yaml":    token,
	}, nil
}

func clickHouseSecrets() ([]byte, error) {
	operator, err := Secret(controlPlaneNamespace, clickHouseOperatorSecret,
		map[string]string{"username": clickHouseOperatorUser, "password": randomHex()})
	if err != nil {
		return nil, err
	}
	documents := [][]byte{operator}
	for _, user := range []struct{ name, secret string }{
		{"loco_migrator", "loco-clickhouse-migrator"},
		{"loco_ingest", "loco-clickhouse-ingest"},
		{"loco_reader", "loco-clickhouse-reader"},
	} {
		password := randomHex()
		dsn := url.URL{Scheme: "clickhouse", User: url.UserPassword(user.name, password), Host: clickHouseHost}
		secret, secretErr := Secret(controlPlaneNamespace, user.secret,
			map[string]string{"password": password, "url": dsn.String()})
		if secretErr != nil {
			return nil, secretErr
		}
		documents = append(documents, secret)
	}
	return joinDocuments(documents), nil
}

func systemIngestToken() ([]byte, error) {
	node, err := namespace(nodeCollectorNamespace, "privileged")
	if err != nil {
		return nil, err
	}
	cluster, err := namespace(clusterCollectorNamespace, "restricted")
	if err != nil {
		return nil, err
	}
	documents := [][]byte{node, cluster}
	token := map[string]string{"token": randomHex()}
	for _, target := range []string{controlPlaneNamespace, nodeCollectorNamespace, clusterCollectorNamespace} {
		secret, secretErr := Secret(target, systemIngestSecret, token)
		if secretErr != nil {
			return nil, secretErr
		}
		documents = append(documents, secret)
	}
	return joinDocuments(documents), nil
}

func namespace(name, podSecurity string) ([]byte, error) {
	return yaml.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{
			fieldName: name,
			"labels": map[string]string{
				"pod-security.kubernetes.io/enforce":         podSecurity,
				"pod-security.kubernetes.io/enforce-version": "latest",
			},
		},
	})
}

func joinDocuments(documents [][]byte) []byte {
	return bytes.Join(documents, []byte("---\n"))
}

// randomHex returns 32 random bytes as 64 hex characters.
func randomHex() string {
	data := make([]byte, 32)
	_, _ = rand.Read(data)
	return hex.EncodeToString(data)
}
