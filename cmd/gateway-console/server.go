package main

import (
	"net/http"
	"strings"
)

// server 是最外层：Host 头检查、安全头、基路径，然后把 /v1/ 交给 API、其余交给静态页面。
//
// 基路径：控制台自己认前缀（默认 /ops），代理不剥它。理由：宿主机 nginx 的 location ^~ /ops/ 原样转给
// oauth2-proxy（--proxy-prefix=/ops/oauth2，登录回调、登出都在 /ops/oauth2/ 下，由代理自己截走），
// 代理再原样转给回环上的控制台。路径在每一跳都一样，nginx 与代理里没有改写规则可以配错，
// 页面（Vite 的 base 是 /ops/）请求 /ops/assets/… 和 /ops/v1/… 也就是它在浏览器地址栏里看到的路径。
type server struct {
	api  http.Handler
	ui   *uiHandler
	base string
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Host")) > 1 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == s.base {
		http.Redirect(w, r, s.base+"/", http.StatusPermanentRedirect)
		return
	}
	if !strings.HasPrefix(r.URL.Path, s.base+"/") {
		http.NotFound(w, r)
		return
	}
	inner := r.Clone(r.Context())
	inner.URL.Path = strings.TrimPrefix(r.URL.Path, s.base)
	inner.URL.RawPath = ""
	if strings.HasPrefix(inner.URL.Path, "/v1/") {
		// API 的应答：不缓存（里面有调用方与租户），不是页面所以什么都不许加载，也不许被嵌进框架。
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		s.api.ServeHTTP(w, inner)
		return
	}
	if s.ui == nil {
		http.NotFound(w, r)
		return
	}
	s.ui.ServeHTTP(w, inner)
}
