package httpapi

import "net/http"

type ResponseWriter interface {
	http.ResponseWriter
	Unwrap() http.ResponseWriter
	Status() int
	BytesWritten() int64
	Committed() bool
}

type tracked struct {
	http.ResponseWriter
	status  int
	written int64
}

func (t *tracked) Unwrap() http.ResponseWriter { return t.ResponseWriter }
func (t *tracked) Status() int {
	if t.status == 0 {
		return http.StatusOK
	}
	return t.status
}

func (t *tracked) BytesWritten() int64 { return t.written }
func (t *tracked) Committed() bool     { return t.status != 0 }
func (t *tracked) WriteHeader(status int) {
	if t.Committed() {
		return
	}
	t.ResponseWriter.WriteHeader(status)
	if status >= 200 || status == 101 {
		t.status = status
	}
}

func (t *tracked) Write(b []byte) (int, error) {
	if !t.Committed() {
		t.status = 200
	}
	n, err := t.ResponseWriter.Write(b)
	t.written += int64(n)
	return n, err
}

type flushWriter struct{ *tracked }

func (f flushWriter) Flush() { f.WriteHeader(200); f.ResponseWriter.(http.Flusher).Flush() }
func NewResponseWriter(w http.ResponseWriter) ResponseWriter {
	t := &tracked{ResponseWriter: w}
	_, flush := w.(http.Flusher)
	h, hijack := w.(http.Hijacker)
	switch {
	case flush && hijack:
		return struct {
			flushWriter
			http.Hijacker
		}{flushWriter{t}, h}
	case flush:
		return flushWriter{t}
	case hijack:
		return struct {
			*tracked
			http.Hijacker
		}{t, h}
	default:
		return t
	}
}
