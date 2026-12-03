// Command onedeploy rolls out artifacts built by onebuilder to servers, by
// product and environment, and keeps a record of what is deployed where.
package main

import (
	"os"

	"github.com/alekzonder/onedeploy/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
