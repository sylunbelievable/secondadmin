package iris14

import (
	"net/http"

	"github.com/kataras/iris/v14"

	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/routing"
)

func Build(routes []routing.Route) (http.Handler, error) {
	if err := routing.Validate(routes); err != nil {
		return nil, err
	}
	app := iris.New()
	app.EditOptions(func(o *iris.Options) {
		o.Router.DisablePathCorrection = true
		o.Router.DisablePathCorrectionRedirection = true
	})
	miss := routing.Fallback(routes)
	app.HandleNoRoute(iris.FromStd(miss))
	app.HandleNoMethod(iris.FromStd(miss))
	for _, rt := range routes {
		app.Handle(rt.Method, rt.Path, iris.FromStd(rt.H))
	}
	if err := app.Build(); err != nil {
		return nil, err
	}
	return routing.Guard(app.Handler, miss), nil
}
