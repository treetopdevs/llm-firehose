package workspacegraph

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var revisionID = regexp.MustCompile(`^[a-f0-9]{40,64}$`)

func (s *Service) Compare(ctx context.Context, id, selected, target string) (Comparison, error) {
	s.mu.Lock()
	r := s.find(id)
	if r == nil {
		s.mu.Unlock()
		return Comparison{}, ErrNotFound
	}
	root, vcs, layout := r.root, r.vcs, r.git
	if target == "" && r.snapshot != nil {
		target = r.snapshot.DefaultTarget
	}
	s.mu.Unlock()
	v := Comparison{Selected: selected, Target: target, SelectedOnly: []string{}, TargetOnly: []string{}, MergeBases: []string{}, ChangedFiles: []string{}, Warnings: []string{}}
	if !revisionID.MatchString(selected) || !revisionID.MatchString(target) {
		return v, errors.New("comparison requires full revision IDs and an explicit target")
	}
	query := func(args ...string) (string, error) { return run(ctx, root, vcs, args...) }
	if vcs == "git" {
		session, e := openGitSession(ctx, layout)
		if e != nil {
			return v, e
		}
		defer session.cleanup()
		query = func(args ...string) (string, error) { return session.run(ctx, args...) }
	}
	var b string
	var e error
	if vcs == "git" {
		b, e = query("rev-list", selected, "^"+target, "--")
		if e != nil {
			return v, e
		}
		v.SelectedOnly = strings.Fields(b)
		b, e = query("rev-list", target, "^"+selected, "--")
		if e != nil {
			return v, e
		}
		v.TargetOnly = strings.Fields(b)
		b, e = query("merge-base", "--all", selected, target)
		if e == nil {
			v.MergeBases = strings.Fields(b)
		} else {
			var exit *exec.ExitError
			if !errors.As(e, &exit) || exit.ExitCode() != 1 {
				return v, e
			}
		}
		b, e = query("diff", "--no-ext-diff", "--no-textconv", "--name-only", "-z", target, selected, "--")
		if e != nil {
			return v, e
		}
		for _, p := range strings.Split(b, "\x00") {
			if p != "" {
				v.ChangedFiles = append(v.ChangedFiles, p)
			}
		}
		v.Changes, v.ChangesTruncated = gitCompareChanges(query, selected, target)
	} else {
		template := `commit_id ++ "\n"`
		b, e = query("log", "--no-graph", "-r", selected+" ~ ancestors("+target+") | (ancestors("+selected+") ~ ancestors("+target+"))", "-T", template)
		if e != nil {
			return v, e
		}
		v.SelectedOnly = strings.Fields(b)
		b, e = query("log", "--no-graph", "-r", "ancestors("+target+") ~ ancestors("+selected+")", "-T", template)
		if e != nil {
			return v, e
		}
		v.TargetOnly = strings.Fields(b)
		b, e = query("log", "--no-graph", "-r", "heads(ancestors("+selected+") & ancestors("+target+"))", "-T", template)
		if e != nil {
			return v, e
		}
		v.MergeBases = strings.Fields(b)
		b, e = query("diff", "--from", target, "--to", selected, "--name-only")
		if e != nil {
			return v, e
		}
		for _, p := range strings.Split(strings.TrimSpace(b), "\n") {
			if p != "" {
				v.ChangedFiles = append(v.ChangedFiles, p)
			}
		}
		v.Changes, v.ChangesTruncated = jjChanges(ctx, root, []string{"--from", target, "--to", selected})
	}
	v.Disconnected = len(v.MergeBases) == 0
	return v, nil
}

// AheadBehind returns (ahead, behind) commit counts of selected relative to
// target using a single lightweight VCS command instead of full diff/file
// comparison. Returns an error when either revision does not exist (preserving
// GC detection semantics for vanished worktrees).
func (s *Service) AheadBehind(ctx context.Context, id, selected, target string) (int, int, error) {
	s.mu.Lock()
	r := s.find(id)
	if r == nil {
		s.mu.Unlock()
		return 0, 0, ErrNotFound
	}
	root, vcs, layout := r.root, r.vcs, r.git
	if target == "" && r.snapshot != nil {
		target = r.snapshot.DefaultTarget
	}
	s.mu.Unlock()
	if !revisionID.MatchString(selected) || !revisionID.MatchString(target) {
		return 0, 0, errors.New("comparison requires full revision IDs and an explicit target")
	}
	if vcs == "git" {
		session, err := openGitSession(ctx, layout)
		if err != nil {
			return 0, 0, err
		}
		defer session.cleanup()
		out, err := session.run(ctx, "rev-list", "--left-right", "--count", target+"..."+selected, "--")
		if err != nil {
			return 0, 0, err
		}
		fields := strings.Fields(out)
		if len(fields) != 2 {
			return 0, 0, fmt.Errorf("unexpected rev-list --count output: %q", strings.TrimSpace(out))
		}
		behind, err := strconv.Atoi(fields[0])
		if err != nil {
			return 0, 0, err
		}
		ahead, err := strconv.Atoi(fields[1])
		if err != nil {
			return 0, 0, err
		}
		return ahead, behind, nil
	}
	template := `"1\n"`
	aheadOut, err := run(ctx, root, vcs, "log", "--no-graph", "-r", selected+" ~ ancestors("+target+") | (ancestors("+selected+") ~ ancestors("+target+"))", "-T", template)
	if err != nil {
		return 0, 0, err
	}
	behindOut, err := run(ctx, root, vcs, "log", "--no-graph", "-r", "ancestors("+target+") ~ ancestors("+selected+")", "-T", template)
	if err != nil {
		return 0, 0, err
	}
	return len(strings.Fields(aheadOut)), len(strings.Fields(behindOut)), nil
}
