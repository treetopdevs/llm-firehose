package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentfirehose/internal/t3links"
)

const t3ThreadUsage = "usage: firehose t3 thread [--provider-dir DIR] [--json] SESSION (a Claude session id, or its first 8 or more characters)"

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

	t3Home := getenv("T3CODE_HOME")
	if t3Home == "" {
		t3Home = filepath.Join(home, ".t3")
	}
	if *dir == "" {
		*dir = filepath.Join(t3Home, "userdata", "logs", "provider")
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
	if len(matched) == 0 {
		fmt.Fprintf(w, "no T3 thread found for session %s\n", session)
		if res.SkippedRecords > 0 {
			fmt.Fprintf(w, "%d query.open records in the T3 logs could not be read\n", res.SkippedRecords)
		}
		return nil
	}
	launcher := "t3"
	if path := filepath.Join(t3Home, "bin", "t3"); isRegularFile(path) {
		launcher = path
	}
	for i, l := range matched {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "thread %s\n  %s session %s\n  last opened %s (%s)\n  %s thread show %s\n",
			l.ThreadID, l.Source, l.SessionID, l.ObservedAt.Format(time.RFC3339), l.Evidence, launcher, l.ThreadID)
	}
	return nil
}

// isRegularFile follows symlinks: a linked launcher still runs.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
