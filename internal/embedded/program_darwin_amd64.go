package embedded

import "embed"

//go:embed files/darwin_amd64
var program embed.FS
