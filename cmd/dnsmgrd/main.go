package main

import (
	"fmt"
	"os"

	"github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/cli"
)

func main() {
	if err := cli.NewRootCmd().Execute(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "dnsmgrd:", err)

		os.Exit(cli.ExitCode(err))
	}
}
