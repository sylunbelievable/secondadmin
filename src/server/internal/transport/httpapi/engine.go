package httpapi

import (
	"fmt"
	"net/http"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/engine/gin"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/engine/iris14"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/routing"
)

type Route = routing.Route
type Build func([]Route) (http.Handler, error)
type Middleware func(http.Handler) http.Handler

func SelectEngine(name string) (Build, error) {
	switch name {
	case config.EngineGin:
		return gin.Build, nil
	case config.EngineIris14:
		return iris14.Build, nil
	}
	return nil, fmt.Errorf("unknown HTTP engine %q", name)
}
