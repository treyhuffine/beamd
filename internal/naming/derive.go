package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// DeriveSources are the values accepted by `--from` / the `from:` config key.
var DeriveSources = []string{"port", "dir", "repo", "branch", "worktree"}

var multiHyphen = regexp.MustCompile(`-{2,}`)

// Sanitize turns an arbitrary string into a single valid RFC 1123 label:
// lowercased, non-[a-z0-9-] replaced with hyphens, runs collapsed, ends
// trimmed, and length-capped to 63 with a hash suffix (so two distinct
// long names don't collide on a hard truncation). Returns "" if nothing
// usable remains.
func Sanitize(s string) string { return truncateLabel(clean(s), 63) }

func clean(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	out := multiHyphen.ReplaceAllString(b.String(), "-")
	return strings.Trim(out, "-")
}

// truncateLabel caps a label at max chars. When it has to cut, it appends "-" +
// the first 6 hex chars of the SHA-256 of the full input so long-but-distinct
// names stay distinct (pattern from portless).
func truncateLabel(s string, max int) string {
	if len(s) <= max {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "-" + hex.EncodeToString(sum[:])[:6] // 7 chars total
	prefix := strings.TrimRight(s[:max-len(suffix)], "-")
	return prefix + suffix
}

// DeriveLabel resolves a `--from` source to a tunnel label, run relative to
// dir (the invocation's cwd). `port` supplies the default/"port" source.
// Every result is sanitized and validated; an unusable source (detached
// HEAD, not a git repo, empty dir name) returns a clear, actionable error.
func DeriveLabel(source string, port int, dir string) (string, error) {
	var label string
	switch source {
	case "", "port":
		return LabelFromPort(port), nil
	case "dir":
		label = Sanitize(filepath.Base(dir))
		if label == "" {
			return "", fmt.Errorf("--from dir: can't derive a label from directory %q", dir)
		}
	case "repo":
		top, err := gitOutput(dir, "rev-parse", "--show-toplevel")
		if err != nil {
			return "", fmt.Errorf("--from repo: not inside a git repository (run from a repo, or use --as)")
		}
		label = Sanitize(filepath.Base(top))
		if label == "" {
			return "", fmt.Errorf("--from repo: repo name %q has no usable label characters", filepath.Base(top))
		}
	case "branch":
		label, err := branchLabel(dir)
		if err != nil {
			return "", err
		}
		if err := ValidateLabel(label); err != nil {
			return "", fmt.Errorf("--from branch: derived label %q is invalid: %w", label, err)
		}
		return label, nil
	case "worktree":
		return worktreeLabel(dir)
	default:
		return "", fmt.Errorf("unknown --from source %q (want one of: %s)", source, strings.Join(DeriveSources, ", "))
	}
	if err := ValidateLabel(label); err != nil {
		return "", fmt.Errorf("--from %s: derived label %q is invalid: %w", source, label, err)
	}
	return label, nil
}

// LabelFromText is the label for a name someone typed: a valid one as it is, and
// otherwise the closest one, so "My App" becomes "my-app". It returns "" if the
// name has no letters or digits.
func LabelFromText(name string) string {
	if ValidateLabel(name) == nil {
		return name
	}
	return Sanitize(name)
}

// projectLabelMax leaves room for the organization, which shares one 63-character
// DNS label with the name on the hosted service.
const projectLabelMax = 40

// ProjectLabel names a link after what someone is working on around dir: the
// project, then the package inside it and the branch when there are several.
//
//	~/code/my-app                     my-app
//	~/code/my-app/apps/web            my-app-web       a package.json of its own
//	a worktree of my-app, on x/login  my-app-login     every worktree has its own app
//
// Outside a git repository it's the folder. It returns "" for a folder that isn't
// a project: the home folder, a temporary folder or /.
func ProjectLabel(dir string) string {
	dir = realPath(dir)
	c, ok := findCheckout(dir)
	if !ok {
		c = checkout{top: dir, project: filepath.Base(dir)}
	}
	home, _ := os.UserHomeDir()
	for _, other := range []string{home, os.TempDir(), "/tmp"} {
		if other != "" && c.top == realPath(other) {
			return ""
		}
	}
	label := clean(c.project)
	for _, part := range []string{packageFolder(dir, c.top), c.worktree} {
		// Folders and branches often repeat the project: my-app-login.
		part = strings.TrimPrefix(clean(part), clean(c.project)+"-")
		if part != "" && part != clean(c.project) {
			label += "-" + part
		}
	}
	return truncateLabel(strings.Trim(label, "-"), projectLabelMax)
}

// checkout is a git working folder: the main one or a linked worktree.
type checkout struct {
	top      string
	project  string // the main checkout's folder, whichever one this is
	worktree string // what tells a linked worktree apart, "" for the main one
}

func findCheckout(dir string) (checkout, bool) {
	out, err := gitOutput(dir, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	lines := strings.Split(out, "\n")
	if err != nil || len(lines) != 3 {
		return checkout{}, false
	}
	top, gitDir, common := realPath(lines[0]), realPath(lines[1]), lines[2]
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	common = realPath(common)
	c := checkout{top: top, project: filepath.Base(top)}
	if gitDir == common {
		return c, true
	}
	// The shared part is my-app/.git, or my-app.git when there's no main checkout.
	c.project = strings.TrimSuffix(filepath.Base(common), ".git")
	if strings.HasPrefix(filepath.Base(common), ".") {
		c.project = filepath.Base(filepath.Dir(common))
	}
	// The end of the branch says what the work is, and what comes before it is
	// who or what made it. Without a branch there's git's own name for the
	// worktree, which is its folder.
	if branch, err := gitOutput(dir, "symbolic-ref", "--short", "HEAD"); err == nil {
		c.worktree = branch[strings.LastIndexByte(branch, '/')+1:]
	} else {
		c.worktree = filepath.Base(gitDir)
	}
	return c, true
}

// packageFolder is the folder of the package around dir, or "" when that's the
// whole checkout.
func packageFolder(dir, top string) string {
	for dir != top && strings.HasPrefix(dir, top+"/") {
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
			return filepath.Base(dir)
		}
		dir = filepath.Dir(dir)
	}
	return ""
}

func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return absClean(p)
}

// branchLabel returns the sanitized current branch. Uses symbolic-ref so it
// works on an unborn branch (fresh repo, no commits) and fails cleanly only
// on detached HEAD.
func branchLabel(dir string) (string, error) {
	br, err := gitOutput(dir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		if !inGitRepo(dir) {
			return "", fmt.Errorf("--from branch: not inside a git repository (run from a repo, or use --as)")
		}
		return "", fmt.Errorf("--from branch: detached HEAD has no branch name — check out a branch or use --as")
	}
	label := Sanitize(br)
	if label == "" {
		return "", fmt.Errorf("--from branch: branch %q has no usable label characters", br)
	}
	return label, nil
}

func inGitRepo(dir string) bool {
	_, err := gitOutput(dir, "rev-parse", "--git-dir")
	return err == nil
}

// worktreeLabel composes <branch>-<repo> as a single label when in a *linked*
// git worktree on a non-default branch (beamd is one DNS label deep, so the
// branch can't be a separate subdomain like in portless). In the primary
// checkout — or on main/master — it falls back to the plain repo name.
func worktreeLabel(dir string) (string, error) {
	top, err := gitOutput(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("--from worktree: not inside a git repository (run from a repo, or use --as)")
	}
	repo := Sanitize(filepath.Base(top))

	gitDir, errA := gitOutput(dir, "rev-parse", "--absolute-git-dir")
	commonDir, errB := gitOutput(dir, "rev-parse", "--git-common-dir")
	linked := errA == nil && errB == nil && absClean(gitDir) != absClean(commonDir)

	if linked {
		if br, err := gitOutput(dir, "symbolic-ref", "--short", "HEAD"); err == nil &&
			br != "" && br != "main" && br != "master" {
			if combined := Sanitize(br + "-" + filepath.Base(top)); combined != "" {
				if err := ValidateLabel(combined); err == nil {
					return combined, nil
				}
			}
		}
	}
	if repo == "" {
		return "", fmt.Errorf("--from worktree: repo name %q has no usable label characters", filepath.Base(top))
	}
	if err := ValidateLabel(repo); err != nil {
		return "", fmt.Errorf("--from worktree: derived label %q is invalid: %w", repo, err)
	}
	return repo, nil
}

func absClean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// gitOutput runs `git -C dir <args...>` and returns trimmed stdout.
func gitOutput(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
