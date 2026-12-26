package main

import (
	"context"
	"errors"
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
	srv := mcp.New(os.Stdin, os.Stdout, "beamd", Version)
	if rc.loginServer == "" {
		rc.mustAuth()
	}
	// The server starts without a login too. The first tool call then hands the
	// agent the link that gets this computer approved, and a later one goes on.
	srv.Connect = func() (*mcp.Session, error) {
		if rc.loginServer != "" && rc.Client == nil {
			acct, prompt, err := approve(rc.loginServer, false, "open your link")
			if err != nil {
				return nil, err
			}
			if acct == nil {
				return nil, errors.New(prompt)
			}
			if _, err := addAccount(acct); err != nil {
				return nil, err
			}
			rc.use(acct)
		}
		return &mcp.Session{
			LC:      ensureAgent(rc, rc.Client.InsecureSkipVerify),
			Account: rc.Server,
			Scope:   rc.Scope,
		}, nil
	}
	if err := srv.Run(context.Background()); err != nil && err != io.EOF {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		os.Exit(1)
	}
}
