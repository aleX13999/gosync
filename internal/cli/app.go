package cli

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/aleX13999/gosync/internal/usecase"
)

func Run(args []string) error {
	if len(args) < 2 || args[0] != "backup" {
		return fmt.Errorf("usage: gosync backup --src PATH --dst PATH")
	}

	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	src := fs.String("src", "", "Source path")
	dst := fs.String("dst", "", "Destination path")
	dryRun := fs.Bool("dry-run", false, "Show plan only")

	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	out, err := usecase.Backup(context.Background(), usecase.BackupInput{
		Source:      *src,
		Destination: *dst,
		DryRun:      *dryRun,
	})

	if err != nil {
		return err
	}

	for _, a := range out.Actions {
		fmt.Printf("%s: %s\n", a.Op, a.Path)
	}
	for _, f := range out.Failures {
		_, err := fmt.Fprintf(os.Stderr, "error: %s %s: %v\n", f.Op, f.Path, f.Err)
		if err != nil {
			return err
		}
	}
	fmt.Printf("scanned=%d copied=%d skipped=%d failed=%d bytes=%d\n",
		out.Scanned, out.Copied, out.Skipped, out.Failed, out.BytesCopied)

	return err
}
