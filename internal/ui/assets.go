// Package ui serves the shared WebView2 theme alongside each window's own assets.
package ui

import (
	_ "embed"
	"io/fs"
	"net/http"
)

//go:embed theme.css
var theme []byte

//go:embed lan.js
var lanJS []byte

func Assets(files fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/theme.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(theme)
	})
	mux.HandleFunc("/lan.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(lanJS)
	})
	mux.Handle("/", http.FileServer(http.FS(files)))
	return mux
}
