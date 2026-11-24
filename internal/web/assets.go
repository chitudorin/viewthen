package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var embeddedAssets embed.FS

func staticHandler() http.Handler {
	sub, err := fs.Sub(embeddedAssets, "static")
	if err != nil {
		panic(err)
	}
	return http.FileServer(http.FS(sub))
}
