package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/sylunbelievable/secondadmin/server/migrations"
)

// Migrate deliberately connects without vector codecs, even on a fresh cluster.
func Migrate(ctx context.Context, writeDSN, cmd string) error {
	cc, _, err := CanonicalizeDSN(writeDSN)
	if err != nil {
		return err
	}
	pool := stdlib.OpenDB(*cc)
	defer pool.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, pool, migrations.Files)
	if err != nil {
		return err
	}
	switch cmd {
	case "up":
		_, err = provider.Up(ctx)
	case "down":
		_, err = provider.Down(ctx)
	case "status":
		statuses, e := provider.Status(ctx)
		if e != nil {
			return e
		}
		for _, s := range statuses {
			fmt.Println(s.Source.Path, s.State)
		}
	default:
		return errors.New("unknown migration command")
	}
	return err
}
