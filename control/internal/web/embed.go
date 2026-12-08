// SPDX-License-Identifier: GPL-3.0-only

package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed ui/* ui/vendor/*
var embeddedUIFS embed.FS

func uiStaticHandler() http.Handler {
	sub, err := fs.Sub(embeddedUIFS, "ui")
	if err != nil {
		panic(err)
	}
	return http.StripPrefix("/ui/", http.FileServer(http.FS(sub)))
}
