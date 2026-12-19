package core

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type otherBodyLimitWriter struct{ http.ResponseWriter }

func (w *otherBodyLimitWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestBodyLimitResponseWriterUnwrapsOnlyKnownCompressionWriter(t *testing.T) {
	base := httptest.NewRecorder()
	other := &otherBodyLimitWriter{base}
	for _, tc := range []struct {
		name string
		in   http.ResponseWriter
		want http.ResponseWriter
	}{
		{"direct", base, base},
		{"compression", &jsonGzipWriter{ResponseWriter: base}, base},
		{"other wrapper", other, other},
		{"compression outside other wrapper", &jsonGzipWriter{ResponseWriter: other}, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := bodyLimitResponseWriter(tc.in); got != tc.want {
				t.Fatalf("body limit writer = %T; want %T", got, tc.want)
			}
		})
	}
}
