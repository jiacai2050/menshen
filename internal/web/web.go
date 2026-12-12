package web

import "embed"

//go:embed assets/* index.html logs.html sessions.html config.html routes.html nav.html footer.html
var Assets embed.FS
