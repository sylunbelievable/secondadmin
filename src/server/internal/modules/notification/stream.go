package notification

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

// StreamRoute 复用标准认证中间件，流式响应不进入 JSON 契约。
func StreamRoute(hub *Hub, authMiddlewares ...httpapi.Middleware) httpapi.Route {
	h := StreamHandler(hub)
	for i := len(authMiddlewares) - 1; i >= 0; i-- {
		h = authMiddlewares[i](h)
	}
	return httpapi.Route{Method: http.MethodGet, Path: basePath + "/stream", H: h}
}

// StreamHandler 为当前用户维持事件流，断开或服务关闭时释放订阅。
func StreamHandler(hub *Hub) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := principal(r.Context())
		if err != nil {
			status := http.StatusUnauthorized
			if e, ok := errors.AsType[*apperr.Error](err); ok {
				status = e.HTTPStatus
			}
			http.Error(w, http.StatusText(status), status)
			return
		}
		c, remove := hub.subscribe(subscriberKey{p.TenantID, p.UserID})
		if c == nil {
			http.Error(w, "通知服务已关闭", http.StatusServiceUnavailable)
			return
		}
		defer remove()
		rc := http.NewResponseController(w)
		if err = rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			http.Error(w, "无法建立事件流", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		if _, err = fmt.Fprint(w, "event: connected\ndata: {\"ok\":true}\n\n"); err != nil || rc.Flush() != nil {
			return
		}
		ticker := time.NewTicker(hub.pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, err = fmt.Fprint(w, ": ping\n\n")
			case data, ok := <-c.frames:
				if !ok {
					return
				}
				_, err = fmt.Fprintf(w, "event: notification\ndata: %s\n\n", data)
			}
			if err != nil || rc.Flush() != nil {
				return
			}
		}
	})
}
