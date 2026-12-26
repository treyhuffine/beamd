package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFindInstall(t *testing.T) {
	const bin = "/node_modules/@beamd/cli-linux-x64/bin/beamd"
	project := filepath.Join(t.TempDir(), "lib")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "package.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for exe, want := range map[string]install{
		"/usr/local/bin/beamd":      {by: "file", dir: "/usr/local/bin/beamd"},
		"/home/me/.local/bin/beamd": {by: "file", dir: "/home/me/.local/bin/beamd"},
		"/usr/local/lib/node_modules/@beamd/cli/node_modules/@beamd/cli-linux-x64/bin/beamd": {by: "npm", dir: "/usr/local"},
		"/home/me/.nvm/versions/node/v24.1.0/lib" + bin:                                      {by: "npm", dir: "/home/me/.nvm/versions/node/v24.1.0"},
		"/home/me/.local/share/pnpm/global/5/.pnpm/@beamd+cli-linux-x64@0.0.15" + bin:        {by: "pnpm"},
		"/home/me/Library/pnpm/global/v11/1403b-18f4/node_modules/.pnpm/x" + bin:             {by: "pnpm"},
		"/home/me/.bun/install/global" + bin:                                                 {by: "bun"},
		"/home/me/.config/yarn/global" + bin:                                                 {by: "yarn"},
		"/home/me/.npm/_npx/0678e3ab4baac55f" + bin:                                          {by: "npx"},
		"/home/me/.cache/pnpm/dlx/abc/node_modules/.pnpm/x" + bin:                            {by: "npx"},
		"/tmp/bunx-501-@beamd/cli@latest" + bin:                                              {by: "npx"},
		"/home/me/shop" + bin:                                                                {by: "project", dir: "/home/me/shop"},
		project + bin:                                                                        {by: "project", dir: project}, // a project that is itself called lib
	} {
		if got := findInstall(exe); got != want {
			t.Errorf("findInstall(%s) = %+v, want %+v", exe, got, want)
		}
	}
}

func TestUpdateNotice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".beamd"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "0.0.15"

	for _, latest := range []string{"", "0.0.15", "0.0.14", "nonsense"} {
		if got := updateNotice(latest); got != "" {
			t.Errorf("updateNotice(%q) = %q, want nothing", latest, got)
		}
	}
	const want = "version 0.0.16 is out, this is 0.0.15. Update with `beamd upgrade`."
	if got := updateNotice("0.0.16"); got != want {
		t.Errorf("first time: %q", got)
	}
	if got := updateNotice("0.0.16"); got != "" {
		t.Errorf("again the same day: %q", got)
	}
	if got := updateNotice("0.0.17"); got == "" {
		t.Error("a newer version yet has to be mentioned at once")
	}
	yesterday := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(home, ".beamd", "update-notice"), yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	if got := updateNotice("0.0.17"); got == "" {
		t.Error("a day later it has to be mentioned again")
	}

	Version = "dev"
	if got := updateNotice("0.0.18"); got != "" {
		t.Errorf("a build from source: %q", got)
	}
}
