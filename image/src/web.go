package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// webDir 优先使用部署指定的目录，默认兼容从仓库根目录、image 目录和 Go 模块目录启动。
func webDir() string {
	if dir := os.Getenv("QINLIN_WEB_DIR"); dir != "" {
		return dir
	}
	for _, dir := range []string{"image/src/web", "src/web"} {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
	}
	return "web"
}

// staticFile 只按需提供预先指定的普通文件，使用修改时间处理缓存验证请求。
func staticFile(path, cache string) http.HandlerFunc {
	// 文件缺失或类型异常时不对错误响应设置公共缓存。
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", cache)
		// Last-Modified 只有秒级精度，复用文件元数据区分同一秒内的更新。
		w.Header().Set("ETag", fmt.Sprintf(`W/"%x-%x"`, opened.ModTime().UnixNano(), opened.Size()))
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		http.ServeContent(w, r, opened.Name(), opened.ModTime(), f)
	}
}

// registerStatic 注册首页、样式、脚本和图标，仅公开指定的静态资源。
func registerStatic(mux *http.ServeMux) {
	dir := webDir()
	const assetCache = "public, max-age=604800"
	mux.HandleFunc("GET /{$}", staticFile(filepath.Join(dir, "index.html"), "no-cache"))
	mux.HandleFunc("GET /assets/login.css", staticFile(filepath.Join(dir, "login.css"), assetCache))
	mux.HandleFunc("GET /assets/login.js", staticFile(filepath.Join(dir, "login.js"), assetCache))
	// 直接响应浏览器的图标请求，避免它进入需要鉴权的门禁接口。
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
}
