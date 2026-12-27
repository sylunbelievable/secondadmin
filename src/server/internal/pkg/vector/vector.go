package vector

import (
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"
	"gorm.io/gorm"
)

func New(values []float32) pgvector.Vector { return pgvector.NewVector(values) }
func CosineDistanceExpr(column string) string {
	return pgx.Identifier(strings.Split(column, ".")).Sanitize() + " <=> ?"
}

func WithHNSWSearch(tx *gorm.DB, efSearch int, iterativeScan bool) error {
	if efSearch <= 0 {
		return errors.New("efSearch must be positive")
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return errors.New("HNSW settings require a transaction")
	}
	if err := tx.Exec("SET LOCAL hnsw.ef_search = " + strconv.Itoa(efSearch)).Error; err != nil {
		return err
	}
	if iterativeScan {
		return tx.Exec("SET LOCAL hnsw.iterative_scan = 'relaxed_order'").Error
	}
	return nil
}
