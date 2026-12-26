package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/dynamismlabs/beamd/internal/config"
	"github.com/dynamismlabs/beamd/internal/daemon"
	"github.com/dynamismlabs/beamd/internal/release"
)

// releasesPage is where upgrade gets new versions. Set at build time to test
// against a page of your own.
var releasesPage = release.Page

const npmPackage = "@beamd/cli"

// install is how this copy of beamd got onto the computer.
type install struct {
	by  string // npm, pnpm, bun, yarn, npx, project or file
	dir string // npm's prefix, the project, or the program itself
}

// findInstall tells the kind of install from where the program is. Package
// managers each have a place of their own for global packages.
func findInstall(exe string) install {
	before := func(mark string) (string, bool) {
		i := strings.Index(exe, mark)
		if i < 0 {
			return "", false
		}
		return exe[:i], true
	}
	for _, m := range []struct{ mark, by string }{
		{"/_npx/", "npx"}, {"/bunx-", "npx"}, {"/pnpm/dlx/", "npx"}, {"/dlx-", "npx"},
		{"/pnpm/global/", "pnpm"},
		{"/install/global/node_modules/", "bun"},
		{"/yarn/global/node_modules/", "yarn"},
	} {
		if _, ok := before(m.mark); ok {
			return install{by: m.by}
		}
	}
	project, ok := before("/node_modules/")
	if !ok {
		return install{by: "file", dir: exe}
	}
	if prefix, ok := strings.CutSuffix(project, "/lib"); ok {
		if _, err := os.Stat(filepath.Join(project, "package.json")); err != nil {
			return install{by: "npm", dir: prefix}
		}
	}
	return install{by: "project", dir: project}
}

func thisInstall() install {
	exe, err := os.Executable()
	if err != nil {
		return install{by: "file"}
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return findInstall(exe)
}

// updateInfo is the "update" field of --json output.
type updateInfo struct {
	Version string `json:"version"`
	Command string `json:"command"`
}

// updateTo returns the update to latest, or nil if this version is as new.
func updateTo(latest string) *updateInfo {
	if !release.Newer(latest, Version) {
		return nil
	}
	command := "beamd upgrade"
	if thisInstall().by == "npx" {
		command = "npx " + npmPackage + "@latest"
	}
	return &updateInfo{Version: latest, Command: command}
}

func (u *updateInfo) String() string {
	how := "Update with"
	if strings.HasPrefix(u.Command, "npx ") {
		how = "Get it with"
	}
	return fmt.Sprintf("version %s is out, this is %s. %s `%s`.", u.Version, Version, how, u.Command)
}

// updateNotice is what to say about latest, at most once a day for each version.
// The rest of the time, and when this version is as new, it is "".
func updateNotice(latest string) string {
	u := updateTo(latest)
	if u == nil {
		return ""
	}
	// The file holds the version, and its time is when it was last mentioned.
	if home, err := os.UserHomeDir(); err == nil {
		path := filepath.Join(home, ".beamd", "update-notice")
		said, _ := os.ReadFile(path)
		if info, err := os.Stat(path); err == nil && string(said) == latest && time.Since(info.ModTime()) < 24*time.Hour {
			return ""
		}
		_ = os.WriteFile(path, []byte(latest), 0o600)
	}
	return u.String()
}

// mentionUpdate tells a person, or the coding agent reading the output, that
// there is a newer version. It writes to stderr, which scripts don't parse.
func mentionUpdate(latest string) {
	if notice := updateNotice(latest); notice != "" {
		fmt.Fprintln(os.Stderr, "beamd:", notice)
	}
}

// upgradeCmd replaces this copy of beamd with the newest version, the way it was
// installed, and moves the background agents to it.
func upgradeCmd(args []string) {
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	check := fs.Bool("check", false, "only say whether there is a newer version")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: beamd upgrade [--check]")
		os.Exit(2)
	}
	if err := upgrade(*check); err != nil {
		fmt.Fprintln(os.Stderr, "upgrade:", err)
		os.Exit(1)
	}
}

func upgrade(checkOnly bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	latest, err := release.Latest(ctx, releasesPage)
	cancel()
	if err != nil {
		return fmt.Errorf("couldn't look up the newest version: %w", err)
	}
	if !release.Valid(Version) {
		return fmt.Errorf("this is a build from source (%s), so update it the way you built it. The newest release is %s", Version, latest)
	}

	if checkOnly {
		if u := updateTo(latest); u != nil {
			fmt.Printf("Beamd %s is out, this is %s. Run `%s`\n", latest, Version, u.Command)
		} else {
			fmt.Printf("Beamd %s is the newest version\n", Version)
		}
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !release.Newer(latest, Version) {
		fmt.Printf("Beamd %s is the newest version\n", Version)
		return moveAgents(exe, Version)
	}

	in := thisInstall()
	switch in.by {
	case "npx":
		fmt.Printf("npx gets Beamd fresh, so there's nothing to update here. For %s, run `npx %s@latest`\n", latest, npmPackage)
		return nil
	case "project":
		return fmt.Errorf("this copy belongs to the project in %s. Update %s to %s there, with the package manager it uses", in.dir, npmPackage, latest)
	case "file":
		err = replaceFile(in.dir, latest)
	default:
		exe, err = updatePackage(in, latest, exe)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Beamd is now %s (it was %s)\n", latest, Version)
	return moveAgents(exe, latest)
}

// updatePackage has the package manager that installed beamd install latest, and
// returns where the program is now.
func updatePackage(in install, latest, exe string) (string, error) {
	pkg := npmPackage + "@" + latest
	args := map[string][]string{
		"npm":  {"npm", "install", "-g", "--prefix", in.dir, pkg},
		"pnpm": {"pnpm", "add", "-g", pkg},
		"bun":  {"bun", "add", "-g", pkg},
		"yarn": {"yarn", "global", "add", pkg},
	}[in.by]
	if in.by == "npm" {
		if !writable(filepath.Join(in.dir, "lib", "node_modules")) {
			return "", fmt.Errorf("npm's folder needs an administrator. Run `sudo npm install -g %s`, then `beamd reload` if you have links open in the background", pkg)
		}
		// Next to this npm folder is the npm it belongs to.
		if own := filepath.Join(in.dir, "bin", "npm"); executable(own) {
			args[0] = own
		}
	}
	fmt.Fprintf(os.Stderr, "Updating to %s with %s\n", latest, in.by)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s couldn't install %s: %w", in.by, pkg, err)
	}
	// Some keep every version in a folder of its own, so look beamd up again.
	for _, candidate := range []string{exe, "beamd"} {
		if versionOf(candidate) == latest {
			return exec.LookPath(candidate)
		}
	}
	return "", fmt.Errorf("%s installed %s, but `beamd` still starts another version. `which -a beamd` shows every copy", in.by, latest)
}

// replaceFile puts the latest program where this one is. The old one stays until
// the new one is downloaded, checked and known to run here.
func replaceFile(path, latest string) error {
	dir := filepath.Dir(path)
	if !writable(dir) {
		return fmt.Errorf("%s needs an administrator. Run `sudo beamd upgrade`", dir)
	}
	fmt.Fprintf(os.Stderr, "Downloading %s\n", latest)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	program, err := release.Binary(ctx, releasesPage, latest, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".beamd-upgrade-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(program)
	if err = errors.Join(err, tmp.Chmod(0o755), tmp.Close()); err != nil {
		return err
	}
	if got := versionOf(tmp.Name()); got != latest {
		return fmt.Errorf("the new version doesn't run on this computer, so nothing changed (it reported %q)", got)
	}
	return os.Rename(tmp.Name(), path)
}

func versionOf(program string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, program, "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func writable(dir string) bool { return syscall.Access(dir, 2) == nil }

func executable(path string) bool { return syscall.Access(path, 1) == nil }

// moveAgents restarts the background agents that run an older version than exe,
// with exe. Their tunnels come back with them. An agent built from source stays.
func moveAgents(exe, version string) error {
	if os.Geteuid() == 0 && os.Getenv("SUDO_USER") != "" {
		fmt.Println("If you have links open in the background, move them to it with `beamd reload`")
		return nil
	}
	accounts, err := config.ListAccounts()
	if err != nil {
		return err
	}
	for _, a := range accounts {
		socket, err := config.AgentSocketFor(a.Server)
		if err != nil || !daemon.IsRunning(socket) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		health, err := daemon.NewLocalClient(socket).Ping(ctx)
		cancel()
		// Agents before 0.0.14 don't say which version they are.
		if err != nil || (health.Version != "" && !release.Newer(version, health.Version)) {
			continue
		}
		// Name the account and the organization the tunnels are in. Otherwise
		// reload follows the beamd.yaml here, which may be about another one.
		args := []string{"reload", "--server", a.Server}
		if saved, err := daemon.LoadSaved(socket); err == nil && saved != nil && saved.Scope != "" {
			args = append(args, "--scope", saved.Scope)
		}
		cmd := exec.Command(exe, args...)
		cmd.Dir = filepath.Dir(socket)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("the background agent for %s didn't move to %s. Run `beamd reload --server %s`", a.Server, version, a.Server)
		}
	}
	return nil
}
