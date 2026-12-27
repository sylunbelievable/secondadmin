package main

import (
	"context"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

var info = httpapi.OpenAPIInfo{Title: "SecondAdmin API", Version: "1.0.0"}

type Ping struct {
	Status      string `json:"status"`
	Engine      string `json:"engine"`
	Environment string `json:"environment"`
}

type EchoInput struct {
	ID      uint64 `path:"id"`
	Message string `json:"message" required:"true"`
}

type Echo struct {
	ID      uint64 `json:"id,string"`
	Message string `json:"message"`
}

func operations(c config.Config) (*httpapi.Registry, error) {
	reg := httpapi.NewRegistry()
	err := httpapi.HandleNoInput(reg, httpapi.Operation{ID: "systemPing", Method: "GET", Path: "/api/v1/system/ping", Access: httpapi.AccessPublic, Summary: "Report server status", Tags: []string{"system"}}, func(context.Context) (Ping, error) {
		return Ping{"ok", c.HTTP.Engine, c.Environment}, nil
	})
	if err != nil {
		return nil, err
	}
	err = httpapi.Handle(reg, httpapi.Operation{ID: "systemEcho", Method: "POST", Path: "/api/v1/system/echo/{id}", Access: httpapi.AccessPublic, Summary: "Echo a message", Tags: []string{"system"}}, func(ctx context.Context, in EchoInput) (Echo, error) {
		return Echo{in.ID, in.Message}, nil
	})
	return reg, err
}
