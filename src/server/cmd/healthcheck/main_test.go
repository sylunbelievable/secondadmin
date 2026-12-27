package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthy(t *testing.T) {
	for _, status := range []int{200, 204, 302, 503} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		if healthy(s.URL) != (status == 200) {
			t.Error(status)
		}
		s.Close()
	}
	if healthy(":") {
		t.Error("invalid URL")
	}
}
