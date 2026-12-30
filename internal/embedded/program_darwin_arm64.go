package embedded

import "embed"

//go:embed files/darwin_arm64
var program embed.FS
