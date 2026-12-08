package web

import (
	"embed"
	"html/template"
	"io/fs"
	"net/http"
)

//go:embed static templates
var embeddedAssets embed.FS

func staticHandler() http.Handler {
	sub, err := fs.Sub(embeddedAssets, "static")
	if err != nil {
		panic(err)
	}
	return http.FileServer(http.FS(sub))
}

func loadPageTemplates() map[string]*template.Template {
	base := template.Must(template.ParseFS(
		embeddedAssets,
		"templates/layout.html",
		"templates/partials/*.html",
	))

	pages := []string{
		"landing.html",
		"era.html",
		"about.html",
		"subscriptions.html",
		"settings.html",
		"privacy.html",
		"terms.html",
		"custom.html",
	}

	out := make(map[string]*template.Template, len(pages))
	for _, name := range pages {
		cloned, err := base.Clone()
		if err != nil {
			panic(err)
		}
		out[name] = template.Must(cloned.ParseFS(embeddedAssets, "templates/"+name))
	}
	return out
}
