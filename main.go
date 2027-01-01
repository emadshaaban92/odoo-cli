// Command odoo-cli puts the external addons of an Odoo project in place.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// version is set by the build.
var version = "dev"

const usage = `odoo-cli gets the external addons listed in odoo-cli.yaml.

Usage:
  odoo-cli [fetch]             put every addon in externalAddonsPath
  odoo-cli checksum [--write]  print each addon's checksum, or save them in the file
  odoo-cli plan                print what a deploy would install and update
  odoo-cli record              save the addons' checksums after a deploy, for plan
  odoo-cli version

Options of fetch and checksum:
  --config FILE                read FILE instead of odoo-cli.yaml
  --to FOLDER                  (fetch) use FOLDER instead of externalAddonsPath

Options of plan and record:
  -d DATABASE                  default: $ODOO_DATABASE or $PGDATABASE
  --addons FOLDER,FOLDER       default: $EXTRA_ADDONS_PATH,$CUSTOM_ADDONS_PATH
  --ignore ADDON,ADDON         default: $ADDONS_IGNORED
  --odoo COMMAND               how to run Odoo, for its version. Default: odoo

The database server comes from the db_* options in $ODOO_RC, and then from the
PG* variables, as in Odoo.

GITLAB_TOKEN is sent to GitLab for addons with private: true.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "odoo-cli:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	command := "fetch" // odoo-cli used to take no arguments
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		command, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	flags.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	var config, to *string
	var write *bool
	var odoo *odooOptions

	configFlag := func() *string { return flags.String("config", "odoo-cli.yaml", "") }

	switch command {
	case "fetch":
		config, to = configFlag(), flags.String("to", "", "")
	case "checksum":
		config, write = configFlag(), flags.Bool("write", false, "")
	case "plan", "record":
		odoo = odooFlags(flags)
	case "version":
		fmt.Println(version)
		return nil
	case "help":
		fmt.Print(usage)
		return nil
	default:
		return fmt.Errorf("there is no command %q. Run odoo-cli help", command)
	}
	flags.Parse(args)
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q. Run odoo-cli help", flags.Arg(0))
	}

	switch command {
	case "checksum":
		return checksum(ctx, *config, *write)
	case "plan":
		return plan(ctx, odoo)
	case "record":
		return record(ctx, odoo)
	}
	c, _, err := loadConfig(*config)
	if err != nil {
		return err
	}
	if *to != "" {
		c.Path = *to
	}
	return fetch(ctx, c)
}
