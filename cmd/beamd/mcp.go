package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/dynamismlabs/beamd/internal/mcp"
)

func mcpCmd(args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))

	rc := resolveContext(cf)
	rc.mustAuth()
	lc := ensureAgent(rc, rc.Client.InsecureSkipVerify)

	srv := mcp.New(lc, os.Stdin, os.Stdout, "beamd", Version)
	srv.Account = rc.Server
	srv.Scope = rc.Scope
	if err := srv.Run(context.Background()); err != nil && err != io.EOF {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		os.Exit(1)
	}
}
