package workspacegraph

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BlameLine says which commit last changed one line of a file.
type BlameLine struct {
	Line       int
	SHA        string // "" when the line is not committed
	AuthorTime time.Time
	Subject    string
	Path       string // the file as that commit names it
}

// BlameFile runs git blame on a file as it is on disk, from line first to last,
// or the whole file when first is 0. It returns the repository identity Capture
// stamps on events in full mode. Like a status scan it never runs a program the
// repository configures.
func BlameFile(ctx context.Context, file string, first, last int) (repoID string, lines []BlameLine, err error) {
	info, err := os.Stat(file)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s is not a file", file)
	}
	// The directory is resolved, not the file: Git tracks a symlink as itself.
	dir, err := canonical(filepath.Dir(file))
	if err != nil {
		return "", nil, err
	}
	layout, err := locateGit(dir)
	if err != nil {
		return "", nil, err
	}
	if layout.top == "" {
		return "", nil, errors.New("not in a Git checkout")
	}
	rel, err := filepath.Rel(layout.top, filepath.Join(dir, filepath.Base(file)))
	if err != nil {
		return "", nil, err
	}
	g, err := openGitSession(ctx, layout)
	if err != nil {
		return "", nil, err
	}
	defer g.cleanup()
	env, cleanup, err := g.checkoutShadow(layout.top)
	if err != nil {
		if e := guardGitConfig(ctx, layout.top); e != nil {
			return "", nil, e
		}
		env = nil
	} else {
		defer cleanup()
	}
	args := []string{"blame", "--porcelain"}
	if first > 0 {
		args = append(args, "-L", strconv.Itoa(first)+","+strconv.Itoa(last))
	}
	out, err := runEnv(ctx, layout.top, "git", env, append(args, "--", filepath.ToSlash(rel))...)
	if err != nil {
		var failed *commandError
		if errors.As(err, &failed) {
			return "", nil, fmt.Errorf("git could not blame %s: it may be untracked, too large, or lack that line", rel)
		}
		return "", nil, fmt.Errorf("git blame %s: %w", rel, err)
	}
	lines, err = parseBlame(out)
	return layout.common, lines, err
}

// parseBlame reads git blame --porcelain, which describes each commit only
// where it first appears.
func parseBlame(out string) ([]BlameLine, error) {
	commits := map[string]*BlameLine{}
	var lines []BlameLine
	var commit *BlameLine
	line := 0
	for len(out) > 0 {
		var text string
		text, out, _ = strings.Cut(out, "\n")
		if commit == nil {
			f := strings.Fields(text)
			if len(f) < 3 || !revisionID.MatchString(f[0]) {
				return nil, errors.New("unexpected git blame output")
			}
			n, err := strconv.Atoi(f[2])
			if err != nil {
				return nil, errors.New("unexpected git blame output")
			}
			line = n
			if commit = commits[f[0]]; commit == nil {
				commit = &BlameLine{SHA: f[0]}
				if strings.Trim(f[0], "0") == "" {
					commit.SHA = ""
				}
				commits[f[0]] = commit
			}
			continue
		}
		if strings.HasPrefix(text, "\t") {
			done := *commit
			done.Line = line
			lines = append(lines, done)
			commit = nil
			continue
		}
		key, value, _ := strings.Cut(text, " ")
		switch key {
		case "author-time":
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				commit.AuthorTime = time.Unix(n, 0).UTC()
			}
		case "summary":
			commit.Subject = value
		case "filename":
			// Git quotes unusual names the way C does, which Go can read.
			if name, err := strconv.Unquote(value); err == nil && strings.HasPrefix(value, "\"") {
				value = name
			}
			commit.Path = value
		}
	}
	return lines, nil
}
