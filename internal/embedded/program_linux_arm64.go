package embedded

import "embed"

//go:embed files/linux_arm64
var program embed.FS
