package main

import (
	"os"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/config"
)

func main() {
	config.SetSaveEnabled(true) // off in a test binary, see config.Save
	os.Exit(cli.Exit(cli.Execute(), os.Stderr))
}
