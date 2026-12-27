package core

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestViewRevalidation(t *testing.T) {
	read := func(session, prior, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-FC-Browser-Session", session)
		r.Header.Set("Accept-Encoding", "gzip")
		if prior != "" {
			r.Header.Set("If-None-Match", prior)
		}
		w := httptest.NewRecorder()
		CompressJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { WriteViewJSON(w, r, body) })).ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Request-ID") == "" {
			t.Fatal(w.Header())
		}
		return w
	}
	body := strings.Repeat("row", 5000)
	first := read("session", "", body)
	tag := first.Header().Get("ETag")
	if first.Code != 200 || tag == "" || first.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal(first.Header())
	}
	repeat := read("session", tag, body)
	if repeat.Code != 304 || repeat.Body.Len() != 0 || repeat.Header().Get("ETag") != tag || repeat.Header().Get("Content-Encoding") != "" {
		t.Fatal(repeat)
	}
	if changed := read("session", tag, body+"!"); changed.Code != 200 || changed.Header().Get("ETag") == tag {
		t.Fatal(changed)
	}
	for _, full := range []*httptest.ResponseRecorder{read("", tag, body), read("session", tag, "small"), read("session", tag, strings.Repeat("x", 129<<10))} {
		if full.Code != 200 || full.Header().Get("ETag") != "" || full.Body.Len() == 0 {
			t.Fatal(full)
		}
	}
}

func BenchmarkViewRevalidation(b *testing.B) {
	for _, size := range []int{550, 13200} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			body := strings.Repeat("some text in the list of workers ", 500)[:size]
			for _, mode := range []string{"original", "changed", "unchanged"} {
				b.Run(mode, func(b *testing.B) {
					r := httptest.NewRequest("GET", "/", nil)
					r.Header.Set("X-FC-Browser-Session", "session")
					r.Header.Set("Accept-Encoding", "gzip")
					handler := CompressJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if mode == "original" {
							WriteJSON(w, 200, body)
						} else {
							WriteViewJSON(w, r, body)
						}
					}))
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, r)
					if mode == "unchanged" {
						r.Header.Set("If-None-Match", w.Header().Get("ETag"))
					}
					b.ReportAllocs()
					for b.Loop() {
						handler.ServeHTTP(httptest.NewRecorder(), r)
					}
				})
			}
		})
	}
}
