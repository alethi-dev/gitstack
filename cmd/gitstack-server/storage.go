package main

import (
	"github.com/urfave/cli/v3"
)

// storageCommand is `gitstack-server storage`.
func storageCommand() *cli.Command {
	return &cli.Command{
		Name:  "storage",
		Usage: "Cloud storage: linking the store to the database (server stopped or in maintenance), and the bucket's read timing",
		Commands: []*cli.Command{
			timeReadsCommand(),
			storageBindCommand(),
		},
	}
}
