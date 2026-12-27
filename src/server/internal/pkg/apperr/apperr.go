package apperr

import (
	"errors"
	"net/http"
)

// Error represents a domain/transport error with explicit HTTP status and safe client payload.
type Error struct {
	Code       string `json:"code"`
	HTTPStatus int    `json:"-"`
	Message    string `json:"message"`
	Details    any    `json:"details,omitempty"`
	Cause      error  `json:"-"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return e.Code + ": " + e.Message + ": " + e.Cause.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// PublicMessage returns a safe message for API responses, redacting all 5xx internal details.
func (e *Error) PublicMessage() string {
	if e == nil {
		return "internal server error"
	}
	if e.HTTPStatus >= http.StatusInternalServerError {
		if e.HTTPStatus == http.StatusServiceUnavailable {
			return "service unavailable"
		}
		return "internal server error"
	}
	if e.Message == "" {
		return http.StatusText(e.HTTPStatus)
	}
	return e.Message
}

// PublicDetails returns client-safe details (always nil for 5xx errors).
func (e *Error) PublicDetails() any {
	if e == nil || e.HTTPStatus >= http.StatusInternalServerError {
		return nil
	}
	return e.Details
}

// From converts any error into an *Error, mapping unknown errors to 500 internal error.
// Always returns a shallow copy when defaulting fields so shared sentinel *Error values are never mutated.
func From(err error) *Error {
	if err == nil {
		return nil
	}
	var appErr *Error
	if errors.As(err, &appErr) && appErr != nil {
		cp := *appErr
		if cp.HTTPStatus == 0 {
			cp.HTTPStatus = http.StatusInternalServerError
		}
		if cp.Code == "" {
			cp.Code = "INTERNAL_ERROR"
		}
		return &cp
	}
	return Internal(err)
}

func BadRequest(code, message string, details ...any) *Error {
	var d any
	if len(details) > 0 {
		d = details[0]
	}
	if code == "" {
		code = "BAD_REQUEST"
	}
	return &Error{Code: code, HTTPStatus: http.StatusBadRequest, Message: message, Details: d}
}

func Unauthorized(message string) *Error {
	if message == "" {
		message = "authentication required"
	}
	return &Error{Code: "UNAUTHORIZED", HTTPStatus: http.StatusUnauthorized, Message: message}
}

func Forbidden(message string) *Error {
	if message == "" {
		message = "permission denied"
	}
	return &Error{Code: "FORBIDDEN", HTTPStatus: http.StatusForbidden, Message: message}
}

func NotFound(message string) *Error {
	if message == "" {
		message = "resource not found"
	}
	return &Error{Code: "NOT_FOUND", HTTPStatus: http.StatusNotFound, Message: message}
}

func MethodNotAllowed(message string) *Error {
	if message == "" {
		message = "method not allowed"
	}
	return &Error{Code: "METHOD_NOT_ALLOWED", HTTPStatus: http.StatusMethodNotAllowed, Message: message}
}

func Conflict(code, message string) *Error {
	if code == "" {
		code = "CONFLICT"
	}
	return &Error{Code: code, HTTPStatus: http.StatusConflict, Message: message}
}

func PayloadTooLarge(message string) *Error {
	if message == "" {
		message = "request body too large"
	}
	return &Error{Code: "PAYLOAD_TOO_LARGE", HTTPStatus: http.StatusRequestEntityTooLarge, Message: message}
}

func TooManyRequests(message string) *Error {
	if message == "" {
		message = "too many requests"
	}
	return &Error{Code: "TOO_MANY_REQUESTS", HTTPStatus: http.StatusTooManyRequests, Message: message}
}

func ServiceUnavailable(message string, cause error) *Error {
	if message == "" {
		message = "service unavailable"
	}
	return &Error{Code: "SERVICE_UNAVAILABLE", HTTPStatus: http.StatusServiceUnavailable, Message: message, Cause: cause}
}

func Internal(cause error) *Error {
	return &Error{
		Code:       "INTERNAL_ERROR",
		HTTPStatus: http.StatusInternalServerError,
		Message:    "internal server error",
		Cause:      cause,
	}
}
