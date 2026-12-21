package main

import (
	"os"

	"github.com/aleX13999/gosync/internal/cli"
)

func main() {
	if err := cli.Run(os.Args[1:]); err != nil {
		os.Exit(1)
	}
}
