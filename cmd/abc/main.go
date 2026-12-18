package main

import (
	"fmt"
	"os"

	"github.com/alecthomas/kong"
	"github.com/dl-alexandre/abc/internal/cli"
	fleetcmd "github.com/dl-alexandre/abc/internal/fleetcmd"
	cliver "github.com/dl-alexandre/cli-tools/version"
)

var (
	version   = "dev"
	gitCommit = "unknown"
	buildTime = "unknown"
)

func main() {
	(fleetcmd.Config{
		Name: "abc", Version: version, Repository: "dl-alexandre/Apple-Business-Connect-CLI",
		Model:       func() any { return &cli.CLI{} },
		Credentials: [][]string{{"ABC_API_CLIENT_ID", "ABC_API_CLIENT_SECRET"}},
	}).Start()

	// Set build-time variables
	cli.Version = version
	cli.GitCommit = gitCommit
	cli.BuildTime = buildTime
	cliver.Version = version
	cliver.GitCommit = gitCommit
	cliver.BuildTime = buildTime
	cliver.BinaryName = "abc"

	var c cli.CLI
	ctx := fleetcmd.Parse(&c,
		kong.Name("abc"),
		kong.Description("CLI for Apple Business Connect API v3.0"),
		kong.UsageOnError(),
		kong.ConfigureHelp(kong.HelpOptions{
			Compact: true,
		}),
		kong.Vars{
			"version": version,
		},
	)

	// Start background update check
	cli.AutoUpdateCheck(c.Cache)

	if ctx.Command() == "version" {
		fmt.Printf("abc %s (commit: %s) built %s\n", version, gitCommit, buildTime)
		os.Exit(0)
	}

	if err := ctx.Run(&c.Globals); err != nil {
		fleetcmd.Report(err, fleetcmd.MachineOutput(os.Args[1:], true))
		os.Exit(1)
	}
}
