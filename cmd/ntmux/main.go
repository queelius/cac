package main

import (
	"os"

	"github.com/queelius/ntmux/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}
