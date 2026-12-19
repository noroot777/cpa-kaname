package web

import (
	_ "embed"
	"net/http"
	"strings"
)

//go:embed dist/index.html
var indexHTML []byte

const IndexPath = "/index.html"

func Serve(path string) (status int, headers http.Header, body []byte) {
	if strings.TrimRight(path, "/") != IndexPath {
		return http.StatusNotFound, http.Header{"Content-Type": []string{"text/plain; charset=utf-8"}}, []byte("not found")
	}
	return http.StatusOK, http.Header{
		"Content-Type":  []string{"text/html; charset=utf-8"},
		"Cache-Control": []string{"no-store"},
	}, indexHTML
}
