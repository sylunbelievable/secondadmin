package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/routing"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/wire"
)

type AccessLevel uint8

const (
	AccessPublic AccessLevel = iota + 1
	AccessAccount
	AccessTenantAdmin
	AccessPlatformAdmin
)

type Operation struct {
	ID, Method, Path, Summary, Description string
	Tags                                   []string
	Access                                 AccessLevel
	SuccessStatus                          int
	// Middleware 在身份校验和注册表指定的操作中间件之后执行。
	Middleware []Middleware
}

type AccessMiddleware map[AccessLevel][]Middleware
type Registry struct {
	AccessMiddleware AccessMiddleware
	// OperationMiddleware 按操作编号注入中间件。
	OperationMiddleware map[string][]Middleware
	routes              []Route
	operations          []contract
}

type contract struct {
	Operation
	input  binding
	output reflect.Type
}

func NewRegistry() *Registry {
	return &Registry{AccessMiddleware: make(AccessMiddleware), OperationMiddleware: make(map[string][]Middleware)}
}
func (r *Registry) Routes() []Route { return slices.Clone(r.routes) }
func Handle[I, O any](r *Registry, op Operation, fn func(context.Context, I) (O, error)) error {
	if strings.TrimSpace(op.ID) == "" || op.Access < AccessPublic || op.Access > AccessPlatformAdmin || fn == nil {
		return fmt.Errorf("invalid operation %q", op.ID)
	}
	for _, c := range r.operations {
		if c.ID == op.ID {
			return fmt.Errorf("duplicate operation %q", op.ID)
		}
	}
	if op.SuccessStatus == 0 {
		op.SuccessStatus = 200
	}
	if op.SuccessStatus < 200 || op.SuccessStatus >= 300 {
		return fmt.Errorf("invalid success status %d", op.SuccessStatus)
	}
	b, err := describe(reflect.TypeFor[I](), op.Path)
	if err != nil {
		return err
	}
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in I
		if err := b.decode(req, reflect.ValueOf(&in).Elem()); err != nil {
			wire.Error(w, req, err)
			return
		}
		out, err := fn(req.Context(), in)
		if err != nil {
			wire.Error(w, req, err)
			return
		}
		if op.SuccessStatus == 204 {
			w.WriteHeader(204)
			return
		}
		wire.Write(w, op.SuccessStatus, struct {
			Code      string `json:"code"`
			Data      O      `json:"data"`
			RequestID string `json:"requestId"`
		}{"OK", out, logger.RequestIDFromContext(req.Context())})
	})
	stack := r.AccessMiddleware[op.Access]
	if op.Access != AccessPublic && len(stack) == 0 {
		return fmt.Errorf("missing access middleware for non-public operation %q (access=%d)", op.ID, op.Access)
	}
	// 先验证访问控制栈，避免操作中间件替代鉴权。
	stack = slices.Concat(stack, r.OperationMiddleware[op.ID], op.Middleware)
	for i := len(stack) - 1; i >= 0; i-- {
		h = stack[i](h)
	}
	routes := append(r.routes, Route{Method: op.Method, Path: op.Path, H: h})
	if err := routing.Validate(routes); err != nil {
		return err
	}
	r.routes = routes
	r.operations = append(r.operations, contract{op, b, reflect.TypeFor[O]()})
	return nil
}

func HandleNoInput[O any](r *Registry, op Operation, fn func(context.Context) (O, error)) error {
	return Handle(r, op, func(ctx context.Context, _ struct{}) (O, error) { return fn(ctx) })
}

func HandleNoOutput[I any](r *Registry, op Operation, fn func(context.Context, I) error) error {
	if op.SuccessStatus == 0 {
		op.SuccessStatus = 204
	}
	return Handle(r, op, func(ctx context.Context, in I) (struct{}, error) { return struct{}{}, fn(ctx, in) })
}

func Bind[I, O any](r *Registry, op Operation, fn func(context.Context, I) (O, error)) error {
	return Handle(r, op, fn)
}
