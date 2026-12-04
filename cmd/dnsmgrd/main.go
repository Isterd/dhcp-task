package main

import (
	"os"

	"github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/cli"
)

func main() {
	if err := cli.NewRootCmd().Execute(); err != nil {
		cli.Report(os.Stderr, err)

		os.Exit(cli.ExitCode(err))
	}
}
