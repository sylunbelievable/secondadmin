package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) != 2 || args[0] != "migrate" || (args[1] != "up" && args[1] != "down" && args[1] != "status") {
		return errors.New("usage: cli migrate up|down|status")
	}
	dsn, err := config.ResolveWriteDSNFromEnv("")
	if err != nil {
		return err
	}
	if dsn == "" {
		return errors.New("DB_WRITE_DSN required")
	}
	return db.Migrate(ctx, dsn, args[1])
}
