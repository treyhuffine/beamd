package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/dynamismlabs/beamd/internal/mcp"
)

func mcpCmd(args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))

	rc := resolveContext(cf)
	srv := mcp.New(os.Stdin, os.Stdout, "beamd", Version)
	srv.UpdateNotice = func(latest string) string {
		if notice := updateNotice(latest); notice != "" {
			return "Beamd " + notice
		}
		return ""
	}
	srv.DefaultName = func(port int) (name, spare string) { return defaultLabel(rc.Cwd, port) }
	if rc.loginServer == "" {
		rc.mustAuth()
	}
	// The server starts without a login too. The first tool call then hands the
	// agent the link that gets this computer approved, and a later one goes on.
	srv.Connect = func() (*mcp.Session, error) {
		if rc.Client == nil {
			rc = resolveContext(cf) // someone may have logged in since
		}
		if rc.Client == nil {
			if rc.loginServer == "" {
				return nil, errors.New(rc.authErr)
			}
			acct, prompt, err := approve(rc.loginServer, false, "open your link")
			if err != nil {
				return nil, err
			}
			if acct == nil {
				return nil, errors.New(strings.Replace(prompt, "run this same command again", "call this tool again", 1))
			}
			if _, err := addAccount(acct); err != nil {
				return nil, err
			}
			rc.use(acct)
		}
		lc, err := connectAgent(rc, rc.Client.InsecureSkipVerify)
		if err != nil {
			return nil, err
		}
		return &mcp.Session{LC: lc, Account: rc.Server, Scope: rc.Scope}, nil
	}
	if err := srv.Run(context.Background()); err != nil && err != io.EOF {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		os.Exit(1)
	}
}
