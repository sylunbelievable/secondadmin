package gin

import (
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/routing"
)

var release = sync.OnceFunc(func() { gin.SetMode(gin.ReleaseMode) })

func Build(routes []routing.Route) (http.Handler, error) {
	if err := routing.Validate(routes); err != nil {
		return nil, err
	}
	release()
	g := gin.New()
	g.RedirectTrailingSlash = false
	g.RedirectFixedPath = false
	g.HandleMethodNotAllowed = true
	if err := g.SetTrustedProxies(nil); err != nil {
		return nil, err
	}
	miss := routing.Fallback(routes)
	fallback := func(c *gin.Context) { miss(c.Writer, c.Request) }
	g.NoRoute(fallback)
	g.NoMethod(fallback)
	for _, rt := range routes {
		parts := strings.Split(rt.Path, "/")
		for i, p := range parts {
			if strings.HasPrefix(p, "{") {
				parts[i] = ":" + p[1:len(p)-1]
			}
		}
		g.Handle(rt.Method, strings.Join(parts, "/"), func(c *gin.Context) {
			r := c.Request
			for _, p := range c.Params {
				r.SetPathValue(p.Key, p.Value)
			}
			r.Pattern = rt.Path
			rt.H.ServeHTTP(c.Writer, r)
		})
	}
	return routing.Guard(g, miss), nil
}
