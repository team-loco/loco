package namespaces

import _ "embed"

// LocoSystem is the manifest of the namespace holding Loco, with its Pod Security labels.
//
//go:embed loco-system.yaml
var LocoSystem []byte
