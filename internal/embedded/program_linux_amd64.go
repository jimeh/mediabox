package embedded

import "embed"

//go:embed files/linux_amd64
var program embed.FS
