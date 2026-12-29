package main

import (
	"fmt"
	"os"
	"path/filepath"
)

const skillCommand = "npx skills add beamd.ai -g"

// mentionSkill says once per computer, below someone's first link, that their
// coding agent can learn to do this. Nothing else tells people who start in the
// terminal. It writes to stderr, which scripts don't parse.
func mentionSkill() {
	if notice := skillNotice(); notice != "" {
		fmt.Fprintln(os.Stderr, "beamd:", notice)
	}
}

// skillNotice is what to say, or "" when it was said before, when an agent here
// already has the skill, and in CI, where nobody could install it.
func skillNotice() string {
	home, err := os.UserHomeDir()
	if err != nil || os.Getenv("CI") != "" {
		return ""
	}
	for _, base := range []string{home, "."} {
		for _, agent := range []string{".agents", ".claude"} {
			if _, err := os.Stat(filepath.Join(base, agent, "skills", "beamd", "SKILL.md")); err == nil {
				return ""
			}
		}
	}
	// Without a place to remember it, it would come up with every link.
	said, err := os.OpenFile(filepath.Join(home, ".beamd", "skill-notice"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return ""
	}
	_ = said.Close()
	return fmt.Sprintf("your coding agent can open links by itself. Teach it once with `%s`.", skillCommand)
}
