package main

import (
	"os"

	"github.com/haskovec/tmoney/internal/cli"
)

func main() {
	os.Exit(cli.Exit(cli.Execute(), os.Stderr))
}
