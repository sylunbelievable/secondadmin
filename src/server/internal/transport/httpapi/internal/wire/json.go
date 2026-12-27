package wire

import (
	"encoding/json"
	"net/http"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
)

type Failure struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId"`
	Details   any    `json:"details,omitempty"`
}

func Error(w http.ResponseWriter, r *http.Request, err error) {
	e := apperr.From(err)
	Write(w, e.HTTPStatus, Failure{e.Code, e.PublicMessage(), logger.RequestIDFromContext(r.Context()), e.PublicDetails()})
}

func Write(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
