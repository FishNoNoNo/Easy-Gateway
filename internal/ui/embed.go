// Package ui embeds the built admin frontend (web/). The build output is not
// committed; dist/.gitkeep only keeps the directory present so go:embed
// compiles on a fresh clone. When the build output is missing, a minimal inline
// page is served so the server still works.
package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the SPA with index.html fallback.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.HandlerFunc(fallback)
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		// Frontend not built: every path gets the build hint page.
		return http.HandlerFunc(fallback)
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(sub, p); err != nil {
			// A path with an extension is a static asset: a miss is a real 404,
			// not a client-side route.
			if strings.Contains(p[strings.LastIndex(p, "/")+1:], ".") {
				http.NotFound(w, r)
				return
			}
			// SPA route: serve index.html.
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

const placeholder = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>easy gateway 管理后台</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
body{font:14px/1.6 system-ui,-apple-system,"Segoe UI",sans-serif;margin:0;background:#0f1115;color:#e6e6e6}
main{max-width:760px;margin:8vh auto;padding:0 24px}
h1{font-size:20px}code{background:#1b1f27;padding:2px 6px;border-radius:4px}
.card{background:#171a21;border:1px solid #262b35;border-radius:12px;padding:20px;margin:16px 0}
</style></head>
<body><main>
<h1>easy gateway</h1>
<div class="card">
<p>前端构建产物尚未生成。API 已可用：</p>
<ul>
<li><code>POST /api/login</code></li>
<li><code>GET /api/overview</code></li>
<li><code>GET /v1/models</code></li>
</ul>
<p>构建前端：<code>cd web &amp;&amp; pnpm install &amp;&amp; pnpm build</code></p>
</div>
</main></body></html>`

func fallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(placeholder))
}
