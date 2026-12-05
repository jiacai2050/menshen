package web

import "embed"

//go:embed assets/* index.html logs.html sessions.html
var Assets embed.FS
