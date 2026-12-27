package naming

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"myapp":          "myapp",
		"MyApp":          "myapp",
		"my_app":         "my-app",
		"feat/x":         "feat-x",
		"  spaced  ":     "spaced",
		"a--b___c":       "a-b-c",
		"--leading":      "leading",
		"trailing--":     "trailing",
		"@org/app":       "org-app",
		"":               "",
		"...":            "",
		"already-valid1": "already-valid1",
	}
	for in, want := range cases {
		if got := Sanitize(in); got != want {
			t.Errorf("Sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeTruncatesWithHash(t *testing.T) {
	long := strings.Repeat("a", 100)
	got := Sanitize(long)
	if len(got) != 63 {
		t.Fatalf("len = %d, want 63", len(got))
	}
	// Two distinct long inputs must not collide on truncation.
	other := strings.Repeat("a", 99) + "b"
	if Sanitize(long) == Sanitize(other) {
		t.Errorf("distinct long names collided: %q", got)
	}
	if err := ValidateLabel(got); err != nil {
		t.Errorf("truncated label is invalid: %v", err)
	}
}

func TestDeriveLabel_PortAndDir(t *testing.T) {
	if got, err := DeriveLabel("port", 3000, "/whatever"); err != nil || got != "3000" {
		t.Errorf("port: got %q, %v", got, err)
	}
	if got, err := DeriveLabel("", 8080, "/whatever"); err != nil || got != "8080" {
		t.Errorf("empty→port: got %q, %v", got, err)
	}
	dir := filepath.Join(t.TempDir(), "My_Project")
	if got, err := DeriveLabel("dir", 0, dir); err != nil || got != "my-project" {
		t.Errorf("dir: got %q, %v", got, err)
	}
}

func TestDeriveLabel_RepoAndBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := filepath.Join(t.TempDir(), "Cool-Repo")
	mustGit(t, "", "init", root)
	mustGit(t, root, "checkout", "-b", "feat/login")

	if got, err := DeriveLabel("repo", 0, root); err != nil || got != "cool-repo" {
		t.Errorf("repo: got %q, %v", got, err)
	}
	if got, err := DeriveLabel("branch", 0, root); err != nil || got != "feat-login" {
		t.Errorf("branch: got %q, %v", got, err)
	}
}

func TestDeriveLabel_Errors(t *testing.T) {
	notRepo := t.TempDir()
	if _, err := DeriveLabel("repo", 0, notRepo); err == nil {
		t.Error("repo outside a git repo should error")
	}
	if _, err := DeriveLabel("branch", 0, notRepo); err == nil {
		t.Error("branch outside a git repo should error")
	}
	if _, err := DeriveLabel("bogus", 0, notRepo); err == nil {
		t.Error("unknown source should error")
	}
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	var full []string
	if dir != "" {
		full = append(full, "-C", dir)
	}
	full = append(full, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestProjectLabel(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "ada")
	t.Setenv("HOME", home)
	code := filepath.Join(home, "code")
	repo := filepath.Join(code, "My Shop")
	for _, dir := range []string{filepath.Join(repo, "apps", "web", "src"), filepath.Join(repo, "docs"), filepath.Join(home, "notes")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{repo, filepath.Join(repo, "apps", "web")} {
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "first")
	// A folder named after a city and a branch named after the work, the way
	// Conductor does it.
	git("worktree", "add", "-q", filepath.Join(code, "workspaces", "tokyo"), "-b", "ada/fix-login")
	git("worktree", "add", "-q", filepath.Join(code, "my-shop-cart"), "-b", "my-shop-cart")
	git("worktree", "add", "-q", "--detach", filepath.Join(code, "my-shop-review"))
	bare := filepath.Join(code, "site", ".bare")
	git("clone", "-q", "--bare", repo, bare)
	git("-C", bare, "worktree", "add", "-q", filepath.Join(code, "site", "dark"), "-b", "dark-mode")

	for dir, want := range map[string]string{
		repo:                               "my-shop",
		filepath.Join(repo, "docs"):        "my-shop",
		filepath.Join(repo, "apps", "web"): "my-shop-web",
		filepath.Join(repo, "apps", "web", "src"):                 "my-shop-web",
		filepath.Join(code, "workspaces", "tokyo"):                "my-shop-fix-login",
		filepath.Join(code, "workspaces", "tokyo", "apps", "web"): "my-shop-web-fix-login",
		filepath.Join(code, "my-shop-cart"):                       "my-shop-cart",
		filepath.Join(code, "my-shop-review"):                     "my-shop-review",
		filepath.Join(code, "site", "dark"):                       "site-dark-mode",
		filepath.Join(home, "notes"):                              "notes",
		home:                                                      "",
		os.TempDir():                                              "",
		"/":                                                       "",
	} {
		if got := ProjectLabel(dir); got != want {
			t.Errorf("ProjectLabel(%q) = %q, want %q", dir, got, want)
		}
	}
	long := filepath.Join(home, strings.Repeat("long-", 20))
	if got := ProjectLabel(long); len(got) > projectLabelMax || ValidateLabel(got) != nil {
		t.Errorf("a long folder gave %q", got)
	}
}

func TestLabelFromText(t *testing.T) {
	for name, want := range map[string]string{
		"web":                      "web",
		"a--b":                     "a--b",
		"Dushanbe":                 "dushanbe",
		"My App":                   "my-app",
		"feature/Login_page":       "feature-login-page",
		"--":                       "",
		strings.Repeat("long", 20): Sanitize(strings.Repeat("long", 20)),
	} {
		if got := LabelFromText(name); got != want {
			t.Errorf("LabelFromText(%q) = %q, want %q", name, got, want)
		}
	}
}
