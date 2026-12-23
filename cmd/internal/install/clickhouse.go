package install

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/team-loco/loco/internal/platformrelease"
)

// clickHouseOperatorSecret holds the login the ClickHouse operator reads once, when it starts.
const clickHouseOperatorSecret = "loco-clickhouse-operator"

var clickHouseResource = schema.GroupVersionResource{
	Group: "clickhouse.altinity.com", Version: "v1", Resource: "clickhouseinstallations",
}

// CheckReplaceable refuses changed Secrets, named as namespace/name, that hold passwords of Loco's own ClickHouse.
// Its operator does not follow a changed Secret.
func (c *Cluster) CheckReplaceable(ctx context.Context, changed []string) error {
	installations, err := c.dynamic.Resource(clickHouseResource).Namespace(platformrelease.Namespace).
		List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list ClickHouse installations: %w", err)
	}
	passwords := map[string]bool{}
	for _, item := range installations.Items {
		passwords[item.GetNamespace()+"/"+clickHouseOperatorSecret] = true
		users, _, usersErr := unstructured.NestedMap(item.Object, "spec", "configuration", "users")
		if usersErr != nil {
			return fmt.Errorf("read ClickHouse installation %s: %w", item.GetName(), usersErr)
		}
		for _, setting := range users {
			source, ok := setting.(map[string]any)
			if !ok {
				continue
			}
			name, _, nameErr := unstructured.NestedString(source, "valueFrom", "secretKeyRef", "name")
			if nameErr != nil {
				return fmt.Errorf("read ClickHouse installation %s: %w", item.GetName(), nameErr)
			}
			passwords[item.GetNamespace()+"/"+name] = true
		}
	}
	var refused []string
	for _, name := range changed {
		if passwords[name] {
			refused = append(refused, name)
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("cannot change %s: the passwords of Loco's own ClickHouse stay as installed; "+
			"put the old value back in the file that holds the Secret", strings.Join(refused, ", "))
	}
	return nil
}
