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

//go:embed airpane.svg
var smallMark []byte

//go:embed airpane.png
var mark []byte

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
	mux.HandleFunc("/airpane.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write(smallMark)
	})
	mux.HandleFunc("/airpane.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(mark)
	})
	mux.Handle("/", http.FileServer(http.FS(files)))
	return mux
}
