package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillNotice(t *testing.T) {
	newHome := func(t *testing.T) string {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("CI", "")
		t.Chdir(t.TempDir())
		if err := os.Mkdir(filepath.Join(home, ".beamd"), 0o700); err != nil {
			t.Fatal(err)
		}
		return home
	}

	t.Run("once per computer", func(t *testing.T) {
		newHome(t)
		if got := skillNotice(); !strings.Contains(got, skillCommand) {
			t.Errorf("first link: %q", got)
		}
		if got := skillNotice(); got != "" {
			t.Errorf("second link: %q", got)
		}
	})

	t.Run("not in CI", func(t *testing.T) {
		newHome(t)
		t.Setenv("CI", "true")
		if got := skillNotice(); got != "" {
			t.Errorf("got %q", got)
		}
	})

	t.Run("not when it can't be remembered", func(t *testing.T) {
		home := newHome(t)
		if err := os.Remove(filepath.Join(home, ".beamd")); err != nil {
			t.Fatal(err)
		}
		if got := skillNotice(); got != "" {
			t.Errorf("got %q", got)
		}
	})

	for _, where := range []string{"home/.agents", "home/.claude", "project/.agents", "project/.claude"} {
		t.Run("not with the skill in "+where, func(t *testing.T) {
			base := newHome(t)
			in, agent, _ := strings.Cut(where, "/")
			if in == "project" {
				base = "."
			}
			dir := filepath.Join(base, agent, "skills", "beamd")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if got := skillNotice(); got != "" {
				t.Errorf("got %q", got)
			}
		})
	}
}
