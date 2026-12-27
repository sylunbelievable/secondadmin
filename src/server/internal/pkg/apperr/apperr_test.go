package apperr

import (
	"errors"
	"net/http"
	"testing"
)

func TestPublicMessageRedacts5xx(t *testing.T) {
	err503 := ServiceUnavailable("postgres password leaked", errors.New("dial tcp failed"))
	if got := err503.PublicMessage(); got != "service unavailable" {
		t.Fatalf("expected redacted 503 message, got %q", got)
	}
	err500 := Internal(errors.New("secret detail"))
	if got := err500.PublicMessage(); got != "internal server error" {
		t.Fatalf("expected redacted 500 message, got %q", got)
	}
}

func TestFromDoesNotMutateSharedSentinel(t *testing.T) {
	sentinel := &Error{Message: "raw"}
	got := From(sentinel)
	if got == sentinel {
		t.Fatal("expected shallow copy")
	}
	if got.HTTPStatus != http.StatusInternalServerError || got.Code != "INTERNAL_ERROR" {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if sentinel.HTTPStatus != 0 || sentinel.Code != "" {
		t.Fatalf("sentinel was mutated: %+v", sentinel)
	}
}
