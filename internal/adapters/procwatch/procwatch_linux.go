//go:build linux

package procwatch

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultLister returns the native Linux /proc-backed process lister, avoiding
// fork/exec of /bin/ps on every poll tick.
func DefaultLister() Lister {
	return procfsLister{}
}

type procfsLister struct{}

func (procfsLister) List() ([]Process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	procs := make([]Process, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statData, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		comm, state, ok := parseLinuxProcStat(string(statData))
		if !ok || comm == "" || state == 'Z' || state == 'X' || state == 'x' {
			continue
		}
		if matchAgent(comm) == "" {
			if cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline")); err == nil && len(cmdline) > 0 {
				if idx := bytes.IndexByte(cmdline, 0); idx > 0 {
					comm = string(cmdline[:idx])
				} else if idx < 0 {
					comm = strings.TrimSpace(string(cmdline))
				}
			}
		}
		procs = append(procs, Process{
			PID:     pid,
			Command: comm,
		})
	}
	return procs, nil
}

func parseLinuxProcStat(stat string) (comm string, state byte, ok bool) {
	open := strings.IndexByte(stat, '(')
	close := strings.LastIndexByte(stat, ')')
	if open < 0 || close <= open || close+2 >= len(stat) {
		return "", 0, false
	}
	return stat[open+1 : close], stat[close+2], true
}
