package platformrelease

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// kubernetesImages holds the kind node images of the oldest and newest Kubernetes versions Loco is tested on.
//
//go:embed kubernetes.json
var kubernetesImages []byte

// OldestKubernetes is the oldest Kubernetes version Loco supports, such as v1.35.0: the minor version of the oldest
// node image it is tested on.
var OldestKubernetes = oldestKubernetes()

func oldestKubernetes() string {
	var images struct {
		Oldest string `json:"oldest"`
	}
	if err := json.Unmarshal(kubernetesImages, &images); err != nil {
		panic(fmt.Sprintf("read kubernetes.json: %v", err))
	}
	_, tag, _ := strings.Cut(images.Oldest, ":v")
	tag, _, _ = strings.Cut(tag, "@")
	major, rest, _ := strings.Cut(tag, ".")
	minor, _, found := strings.Cut(rest, ".")
	if major == "" || !found {
		panic("kubernetes.json: the oldest image " + images.Oldest + " has no vX.Y.Z tag")
	}
	return fmt.Sprintf("v%s.%s.0", major, minor)
}
