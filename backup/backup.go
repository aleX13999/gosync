package backup

import (
	"context"

	"github.com/aleX13999/gosync/internal/usecase"
)

type Config = usecase.BackupInput
type Result = usecase.BackupOutput

func Run(ctx context.Context, cfg Config) (Result, error) {
	return usecase.Backup(ctx, cfg)
}
