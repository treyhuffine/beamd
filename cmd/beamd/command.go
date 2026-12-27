package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dynamismlabs/beamd/internal/naming"
)

// command is what `beamd run` starts.
type command struct {
	args []string
	// script is what a package.json script runs, "" when it isn't one.
	script string
	// launcher is true for a command that starts others, so that the app may be
	// any of them.
	launcher bool
	// several is true when it starts more than one app. Those know each other's
	// ports, so none of them may be moved.
	several bool
	// movesItself is true for a dev server that takes the next port when its usual
	// one is in use. It keeps its usual one, which the project's settings and the
	// browser's cookies are tied to.
	movesItself bool
}

// words is the command as far as we know it, for recognizing a framework.
func (cmd *command) words() []string {
	return append(slices.Clone(cmd.args), strings.Fields(cmd.script)...)
}

// launchers start other programs. The ones in several start more than one.
var (
	launchers = []string{"npm", "pnpm", "yarn", "bun", "make", "just", "task", "mise", "sh", "bash", "zsh", "dotenv", "doppler", "infisical", "op"}
	several   = []string{"turbo", "nx", "lerna", "concurrently", "npm-run-all", "npm-run-all2", "run-p", "run-pty", "mprocs", "foreman", "overmind", "hivemind", "honcho", "process-compose", "docker", "docker-compose", "tilt"}

	movers = []string{"vite", "vp", "astro", "nuxt", "nuxi", "react-router", "rsbuild", "webpack", "webpack-dev-server", "parcel", "wrangler"}

	wordEnds = regexp.MustCompile(`[\s"'();|&]+`)
	loneAnd  = regexp.MustCompile(`(^|[^&>])&([^&>]|$)`)
	runsMore = regexp.MustCompile(`\b(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?([\w:.-]+)`)
)

// findCommand turns the words after `beamd run` into a command. Without any it's
// the project's dev script, and a single word can be the name of another script.
// literal words are a command and nothing else.
func findCommand(words []string, literal bool, cwd string) (*command, error) {
	pkg := findPackage(cwd)
	if len(words) == 0 {
		if script := pkg.startScript(); script != "" && !literal {
			return pkg.run(script), nil
		}
		return nil, fmt.Errorf("there's no package.json with a \"dev\" script here, so say what starts your app:\n\n"+
			"  %s run <command>\n\nFor example, `%s run python manage.py runserver`", self(), self())
	}
	if len(words) == 1 && !literal && pkg.has(words[0]) {
		return pkg.run(words[0]), nil
	}
	if !canRun(words[0], cwd) {
		msg := fmt.Sprintf("can't find the command %q", words[0])
		switch {
		case pkg != nil && !pkg.installed(cwd):
			msg += ". This project's packages aren't installed yet"
		case len(words) == 1 && naming.LabelFromText(words[0]) != "":
			msg += fmt.Sprintf(". To name the link, use `%s run --as %s`", self(), naming.LabelFromText(words[0]))
		}
		return nil, errors.New(msg)
	}
	base := filepath.Base(words[0])
	cmd := &command{args: slices.Clone(words)}
	if name := scriptIn(words); pkg.has(name) {
		cmd.script = pkg.Scripts[name]
	}
	cmd.several = slices.Contains(several, base) || pkg.startsSeveral(strings.Join(words, " "), 0)
	cmd.launcher = cmd.several || slices.Contains(launchers, base)
	cmd.movesItself = !cmd.several && movesItself(cmd.words())
	return cmd, nil
}

// movesItself recognizes the dev servers in movers, and that of Next.js, whose
// production server doesn't look for another port.
func movesItself(words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool {
		name := filepath.Base(word)
		return slices.Contains(movers, name) || name == "next" && slices.Contains(words, "dev")
	})
}

// scriptIn is the script a package manager is told to run, or "". It doesn't
// look past flags, which can point it at another package.
func scriptIn(words []string) string {
	if len(words) < 2 || !slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, words[0]) {
		return ""
	}
	if words[1] == "run" && len(words) > 2 {
		return words[2]
	}
	return words[1]
}

// canRun reports whether name is a program, looked up the way the command will be.
func canRun(name, cwd string) bool {
	dirs := filepath.SplitList(augmentPath(cwd))
	if strings.Contains(name, "/") {
		dirs = []string{""}
	}
	for _, dir := range dirs {
		file := filepath.Join(dir, name)
		if !filepath.IsAbs(file) {
			file = filepath.Join(cwd, file)
		}
		if fi, err := os.Stat(file); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

// packageFile is the package.json around a folder. All of its methods work on
// nil, which has no scripts.
type packageFile struct {
	dir            string
	Scripts        map[string]string `json:"scripts"`
	PackageManager string            `json:"packageManager"`
}

// findPackage returns the nearest package.json at dir or above it, which is the
// one a package manager would use, or nil.
func findPackage(dir string) *packageFile {
	for {
		if p := readPackage(dir); p != nil {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func readPackage(dir string) *packageFile {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil
	}
	p := &packageFile{dir: dir}
	_ = json.Unmarshal(b, p) // a broken file has no scripts, and npm says why
	return p
}

func (p *packageFile) has(script string) bool {
	return p != nil && p.Scripts[script] != ""
}

// startScript is the script that starts the project for development, or "".
func (p *packageFile) startScript() string {
	for _, name := range []string{"dev", "start"} {
		if p.has(name) {
			return name
		}
	}
	return ""
}

// run is the command for one of the scripts.
func (p *packageFile) run(script string) *command {
	text := p.Scripts[script]
	severalApps := p.startsSeveral(text, 0)
	return &command{
		args:        []string{p.manager(), "run", script},
		script:      text,
		launcher:    true,
		several:     severalApps,
		movesItself: !severalApps && movesItself(strings.Fields(text)),
	}
}

// startsSeveral reports whether a line of shell starts more than one program that
// keeps running, itself or through the scripts it runs.
func (p *packageFile) startsSeveral(line string, depth int) bool {
	if loneAnd.MatchString(line) || strings.Contains(line, "--parallel") {
		return true
	}
	for _, word := range wordEnds.Split(line, -1) {
		if slices.Contains(several, filepath.Base(word)) {
			return true
		}
	}
	if p == nil || depth > 5 {
		return false
	}
	return slices.ContainsFunc(runsMore.FindAllStringSubmatch(line, -1), func(m []string) bool {
		return p.has(m[1]) && p.startsSeveral(p.Scripts[m[1]], depth+1)
	})
}

// installed reports whether the project has its packages, here or higher up in a
// monorepo.
func (p *packageFile) installed(cwd string) bool {
	return augmentPath(cwd) != os.Getenv("PATH")
}

// manager is the package manager the project uses.
func (p *packageFile) manager() string {
	lockfiles := []struct{ file, manager string }{
		{"pnpm-lock.yaml", "pnpm"},
		{"yarn.lock", "yarn"},
		{"bun.lock", "bun"},
		{"bun.lockb", "bun"},
		{"package-lock.json", "npm"},
	}
	// In a monorepo both of these are at the top.
	for dir := p.dir; ; dir = filepath.Dir(dir) {
		if at := readPackage(dir); at != nil && at.PackageManager != "" {
			name, _, _ := strings.Cut(at.PackageManager, "@")
			return name
		}
		for _, l := range lockfiles {
			if _, err := os.Stat(filepath.Join(dir, l.file)); err == nil {
				return l.manager
			}
		}
		if dir == filepath.Dir(dir) {
			return "npm"
		}
	}
}
