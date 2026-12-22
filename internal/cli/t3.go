package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentfirehose/internal/t3links"
)

const t3ThreadUsage = "usage: firehose t3 thread [--provider-dir DIR] [--json] SESSION (a Claude session id, or its first 8 or more characters)"

// T3 implements "firehose t3 SUBCOMMAND"; thread is the only one.
func T3(args []string, getenv func(string) string, home string, w io.Writer) error {
	if len(args) == 0 || args[0] != "thread" {
		return fmt.Errorf("%s", t3ThreadUsage)
	}
	return T3Thread(args[1:], getenv, home, w)
}

// T3Thread implements "firehose t3 thread": which T3 Code thread ran a Claude
// session. It reads T3's provider logs, writes nothing, and runs nothing.
func T3Thread(args []string, getenv func(string) string, home string, w io.Writer) error {
	fs := flag.NewFlagSet("t3 thread", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("provider-dir", "", "T3 provider log directory")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%v\n%s", err, t3ThreadUsage)
	}
	if fs.NArg() != 1 || len(fs.Arg(0)) < 8 {
		return fmt.Errorf("%s", t3ThreadUsage)
	}
	session := fs.Arg(0)

	defaultHome := filepath.Join(home, ".t3")
	t3Home := getenv("T3CODE_HOME")
	if t3Home == "" {
		t3Home = defaultHome
	}
	// Absolute, because the printed command can be run from any directory.
	t3Home, err := filepath.Abs(t3Home)
	if err != nil {
		return err
	}
	logHome := t3Home
	if *dir == "" {
		*dir = filepath.Join(t3Home, "userdata", "logs", "provider")
	} else {
		logHome = t3HomeOf(*dir)
	}

	res := t3links.Read(*dir)
	matched := []t3links.Link{}
	for _, l := range res.Links {
		if strings.HasPrefix(l.SessionID, session) {
			matched = append(matched, l)
		}
	}
	res.Links = matched
	if *asJSON {
		return json.NewEncoder(w).Encode(res)
	}
	// Buffered, so that one write reports whether all of it got out.
	var out bytes.Buffer
	if len(matched) == 0 {
		fmt.Fprintf(&out, "no T3 thread found for session %s\n", session)
		if res.SkippedRecords > 0 {
			fmt.Fprintf(&out, "%d query.open records in the T3 logs could not be read\n", res.SkippedRecords)
		}
	} else {
		show := t3ShowCommand(t3Home, logHome, defaultHome)
		for i, l := range matched {
			if i > 0 {
				fmt.Fprintln(&out)
			}
			fmt.Fprintf(&out, "thread %s\n  %s session %s\n  last opened %s (%s)\n",
				l.ThreadID, l.Source, l.SessionID, l.ObservedAt.Format(time.RFC3339), l.Evidence)
			if show == "" {
				fmt.Fprintln(&out, "  open it from the T3 install that wrote these logs")
			} else {
				fmt.Fprintf(&out, "  %s %s\n", show, l.ThreadID)
			}
		}
	}
	_, err = w.Write(out.Bytes())
	return err
}

// t3HomeOf returns the T3 home a provider log directory belongs to, or "" when
// the directory is not in the place T3 keeps its logs.
func t3HomeOf(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	t3Home, ok := strings.CutSuffix(abs, filepath.Join(string(filepath.Separator), "userdata", "logs", "provider"))
	if !ok {
		return ""
	}
	return t3Home
}

// t3ShowCommand is the command that opens a thread of logHome, without the
// thread id, or "" when that home is unknown. The program comes from the user's
// own t3Home, never from beside the logs. The log home is named unless both homes
// are the default, because T3CODE_HOME decides otherwise which one t3 reads.
func t3ShowCommand(t3Home, logHome, defaultHome string) string {
	if logHome == "" {
		return ""
	}
	launcher := "t3"
	if path := filepath.Join(t3Home, "bin", "t3"); isRegularFile(path) {
		launcher = shellQuote(path)
	}
	if logHome == defaultHome && t3Home == defaultHome {
		return launcher + " thread show"
	}
	return launcher + " thread show --base-dir " + shellQuote(logHome)
}

// shellQuote makes s one word of a POSIX shell command, unchanged when it
// already is one.
func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

// isRegularFile follows symlinks: a linked launcher still runs.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
