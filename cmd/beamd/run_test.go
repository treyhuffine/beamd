package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The tests start this binary as the apps a command would start. helperApps says
// which: "delay address kind", separated by commas.
const helperApps = "BEAMD_TEST_APPS"

func TestMain(m *testing.M) {
	apps := os.Getenv(helperApps)
	if apps == "" {
		os.Exit(m.Run())
	}
	for app := range strings.SplitSeq(apps, ",") {
		var delay time.Duration
		var ms int
		var address, kind string
		if _, err := fmt.Sscan(app, &ms, &address, &kind); err != nil {
			panic(err)
		}
		delay = time.Duration(ms) * time.Millisecond
		go func() {
			time.Sleep(delay)
			ln, err := net.Listen("tcp", address)
			if err != nil {
				panic(err)
			}
			_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if kind == "page" {
					w.Header().Set("Content-Type", "text/html")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = io.WriteString(w, kind)
			}))
		}()
	}
	time.Sleep(time.Minute)
}

func TestSplitRunArgs(t *testing.T) {
	type split struct {
		flags   []string
		name    string
		command []string
		literal bool
	}
	for in, want := range map[string]split{
		"":                               {nil, "", nil, false},
		"next dev":                       {nil, "", []string{"next", "dev"}, false},
		"--name web next dev --port 4":   {[]string{"--name", "web"}, "", []string{"next", "dev", "--port", "4"}, false},
		"--name=web --json dev":          {[]string{"--name=web", "--json"}, "", []string{"dev"}, false},
		"--name web":                     {[]string{"--name", "web"}, "", nil, false},
		"-- vite":                        {nil, "", []string{"vite"}, true},
		"--json -- vite":                 {[]string{"--json"}, "", []string{"vite"}, true},
		"web -- npm run dev":             {nil, "web", []string{"npm", "run", "dev"}, true},
		"--json web -- vite":             {[]string{"--json"}, "web", []string{"vite"}, true},
		"web --config c.yaml -- vite":    {[]string{"--config", "c.yaml"}, "web", []string{"vite"}, true},
		"npm run dev -- --port 4":        {nil, "", []string{"npm", "run", "dev", "--", "--port", "4"}, false},
		"vite -- --port 4":               {nil, "", []string{"vite", "--", "--port", "4"}, false},
		"pnpm --filter web dev -- --log": {nil, "", []string{"pnpm", "--filter", "web", "dev", "--", "--log"}, false},
	} {
		var got split
		got.flags, got.name, got.command, got.literal = splitRunArgs(strings.Fields(in), clientFlagValueNames("name"))
		if len(got.flags) == 0 {
			got.flags = nil
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("splitRunArgs(%q)\n got %+v\nwant %+v", in, got, want)
		}
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestFindCommand(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "package.json"), `{"packageManager": "pnpm@10.1.0", "scripts": {
		"dev": "next dev",
		"dev:api": "tsx watch server.ts",
		"dev:both": "npm run dev & npm run dev:api",
		"dev:all": "NODE_ENV=development turbo run dev",
		"dev:everything": "npm run dev:all",
		"dev:logs": "next dev 2>&1 && echo done",
		"preview": "next start"}}`)
	for _, bin := range []string{"next", "vite", "turbo", "wrangler", "npm", "python"} {
		write(t, filepath.Join(root, "node_modules", ".bin", bin), "#!/bin/sh\n")
	}
	write(t, filepath.Join(root, "site", "yarn.lock"), "")
	write(t, filepath.Join(root, "site", "package.json"), `{"scripts": {"start": "vite"}}`)
	write(t, filepath.Join(root, "site", "src", "main.ts"), "")

	type found struct {
		args                           string
		launcher, several, movesItself bool
	}
	for _, tc := range []struct {
		dir, words string
		literal    bool
		want       found
	}{
		{"", "", false, found{"pnpm run dev", true, false, true}},
		{"", "dev:api", false, found{"pnpm run dev:api", true, false, false}},
		{"", "dev:both", false, found{"pnpm run dev:both", true, true, false}},
		{"", "dev:all", false, found{"pnpm run dev:all", true, true, false}},
		{"", "dev:everything", false, found{"pnpm run dev:everything", true, true, false}},
		{"", "dev:logs", false, found{"pnpm run dev:logs", true, false, true}},
		{"", "preview", false, found{"pnpm run preview", true, false, false}},
		{"", "next dev -p 4000", false, found{"next dev -p 4000", false, false, true}},
		{"", "npm run dev:both", false, found{"npm run dev:both", true, true, false}},
		{"", "turbo dev", false, found{"turbo dev", true, true, false}},
		{"", "python app.py", true, found{"python app.py", false, false, false}},
		{"site/src", "", false, found{"yarn run start", true, false, true}},
	} {
		cmd, err := findCommand(strings.Fields(tc.words), tc.literal, filepath.Join(root, tc.dir))
		if err != nil {
			t.Errorf("run %q in %q: %v", tc.words, tc.dir, err)
			continue
		}
		if got := (found{strings.Join(cmd.args, " "), cmd.launcher, cmd.several, cmd.movesItself}); got != tc.want {
			t.Errorf("run %q in %q\n got %+v\nwant %+v", tc.words, tc.dir, got, tc.want)
		}
	}

	for words, want := range map[string]string{
		"web":       "beamd run --as web",
		"nope --hi": `can't find the command "nope"`,
	} {
		if _, err := findCommand(strings.Fields(words), false, root); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("run %q: error %v, want it to say %q", words, err, want)
		}
	}
	if _, err := findCommand([]string{"dev"}, true, root); err == nil {
		t.Error("a word after -- was taken for a script")
	}
	if _, err := findCommand(nil, false, t.TempDir()); err == nil || !strings.Contains(err.Error(), "beamd run <command>") {
		t.Errorf("a folder without scripts gave %v", err)
	}
}

// A command's app is found by what it opened, whatever it was told.
func TestAppWait(t *testing.T) {
	port := func() string { return fmt.Sprint(steadyPort(t.Name())) }
	web := port()
	api := fmt.Sprint(freePort())
	helper := fmt.Sprint(freePort())
	for _, tc := range []struct {
		name, apps string
		wait       appWait
		port, host string
		others     int
	}{
		{"on the port it was given", "0 127.0.0.1:" + web + " api", appWait{trusted: true}, web, "", 0},
		{"a dev server on its own port", "0 [::1]:" + web + " page", appWait{framework: true}, web, "::1", 0},
		{"a dev server with a port for itself", "0 127.0.0.1:" + helper + " page,300 127.0.0.1:" + web + " page", appWait{framework: true}, web, "127.0.0.1", 0},
		{"an API that's up before the website", "0 127.0.0.1:" + api + " api,900 127.0.0.1:" + web + " page", appWait{}, web, "127.0.0.1", 0},
		{"only an API", "0 127.0.0.1:" + api + " api", appWait{}, api, "127.0.0.1", 0},
		{"two websites", "0 127.0.0.1:" + web + " page,200 127.0.0.1:" + fmt.Sprint(steadyPort("other")) + " page", appWait{}, "", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wait.trusted {
				_, _ = fmt.Sscan(web, &tc.wait.port)
			}
			cmd := &command{args: []string{os.Args[0]}}
			app, err := cmd.start(append(os.Environ(), helperApps+"="+tc.apps), true)
			if err != nil {
				t.Fatal(err)
			}
			defer app.stop(false)
			tc.wait.limit = 20 * time.Second
			got, others, err := tc.wait.find(app)
			if err != nil {
				t.Fatal(err)
			}
			if tc.port != "" && fmt.Sprint(got.Port) != tc.port || tc.port != "" && got.Host != tc.host || len(others) != tc.others {
				t.Errorf("got port %d on %q and %d others, want %s on %q and %d", got.Port, got.Host, len(others), tc.port, tc.host, tc.others)
			}
		})
	}

	app, err := (&command{args: []string{"sh", "-c", "exit 3"}}).start(os.Environ(), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := (appWait{}).find(app); err == nil || app.code() != 3 {
		t.Errorf("a command that ended gave %v and code %d", err, app.code())
	}
}

func TestSteadyPort(t *testing.T) {
	first := steadyPort("my-app")
	if again := steadyPort("my-app"); again != first {
		t.Errorf("my-app got port %d and then %d", first, again)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", first))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	if next := steadyPort("my-app"); next == first {
		t.Errorf("port %d was handed out while in use", next)
	}
}
