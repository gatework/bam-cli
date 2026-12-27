package registration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/store/environment"
)

// Reader selects an evidence file. For a named environment, the identity
// recorded inside the database must match even when reading a public export.
// Leave Environment empty only when inspecting a standalone file by path.
type Reader struct {
	Path        string
	Environment string
}

func (r Reader) read(ctx context.Context, query func(*sql.DB) error) error {
	return environment.Read(ctx, r.Path, func(db *sql.DB) error {
		if r.Environment != "" {
			// Check identity inside the same generation as the evidence read.
			var match bool
			if err := db.QueryRowContext(ctx, "SELECT count(*)=1 AND min(environment)=? FROM metadata", r.Environment).Scan(&match); err != nil {
				return fmt.Errorf("bam: inspect environment: %w", err)
			}
			if !match {
				return errors.New("BAM 数据库与所选环境不符")
			}
		}
		return query(db)
	})
}
