package web

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

//go:embed static/*
var embeddedStatic embed.FS

// RequiredAssets lists static files that must be embedded for selftest.
var RequiredAssets = []string{
	"index.html",
	"styles.css",
	"app.js",
	"manifest.webmanifest",
	"sw.js",
	"icon.svg",
}

// HasEmbeddedAssets verifies that all required UI assets are embedded in the binary.
func HasEmbeddedAssets() error {
	sub, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		return fmt.Errorf("埋め込み静的ファイルの読み込みに失敗しました: %w", err)
	}
	for _, name := range RequiredAssets {
		data, err := fs.ReadFile(sub, name)
		if err != nil || len(data) == 0 {
			return fmt.Errorf("必須の埋め込みファイルが不足しています: %s", name)
		}
	}
	return nil
}

// NewHandler serves static PWA files from staticDir if non-empty (dev override), or go:embed otherwise.
func NewHandler(staticDir string) (http.Handler, error) {
	var fsys fs.FS
	if strings.TrimSpace(staticDir) != "" {
		fsys = os.DirFS(staticDir)
	} else {
		sub, err := fs.Sub(embeddedStatic, "static")
		if err != nil {
			return nil, err
		}
		fsys = sub
	}

	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean("/" + r.URL.Path)
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/uploads/") {
			http.NotFound(w, r)
			return
		}
		if p == "/" || p == "/index.html" {
			// Ensure HTML shell is never cached with personal data
			w.Header().Set("Cache-Control", "no-cache")
			serveIndex(w, fsys)
			return
		}
		if p == "/sw.js" {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Service-Worker-Allowed", "/")
		}
		if p == "/manifest.webmanifest" {
			w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		}

		// Verify file exists; otherwise fall back to index.html for SPA routes
		rel := strings.TrimPrefix(p, "/")
		if _, err := fs.Stat(fsys, rel); err != nil {
			w.Header().Set("Cache-Control", "no-cache")
			serveIndex(w, fsys)
			return
		}
		fileServer.ServeHTTP(w, r)
	}), nil
}

func serveIndex(w http.ResponseWriter, fsys fs.FS) {
	data, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		http.Error(w, "画面の読み込みに失敗しました", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
