package notifier

import (
	"html/template"
	"log"
	"net/http"

	"notifier/web"
)

var pageTemplates = map[string]*template.Template{}

func init() {
	layout, err := web.Templates.ReadFile("html/layout.html")
	if err != nil {
		panic(err)
	}
	base := template.Must(template.New("layout").Parse(string(layout)))
	pages := map[string]string{
		"pages":       "pages.html",
		"route":       "route.html",
		"filters":     "filters.html",
		"filter_edit": "filter_edit.html",
		"email":       "email.html",
		"telegram":    "telegram.html",
		"settings":    "settings.html",
	}
	for name, file := range pages {
		source, err := web.Templates.ReadFile("html/" + file)
		if err != nil {
			panic(err)
		}
		t := template.Must(base.Clone())
		pageTemplates[name] = template.Must(t.Parse(string(source)))
	}
}

func renderPage(w http.ResponseWriter, name string, data configView) {
	t, ok := pageTemplates[name]
	if !ok {
		http.Error(w, "page not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := t.Execute(w, data); err != nil {
		log.Printf("render page %s: %v", name, err)
	}
}

func staticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.StripPrefix("/static/", http.FileServer(http.FS(web.Static))).ServeHTTP(w, r)
	})
}

func starterFilter() string {
	return web.StarterFilter
}
