package main

import (
	"os"

	"github.com/queelius/cac/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}
