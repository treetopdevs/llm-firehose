//go:build darwin

package procwatch

import (
	"os"

	"golang.org/x/sys/unix"
)

const darwinSZOMB = 5

// DefaultLister returns the native macOS sysctl-backed process lister,
// avoiding fork/exec of /bin/ps on every poll tick while remaining CGO_ENABLED=0.
func DefaultLister() Lister {
	return sysctlLister{}
}

type sysctlLister struct{}

func (sysctlLister) List() ([]Process, error) {
	kprocs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	procs := make([]Process, 0, len(kprocs))
	for i := range kprocs {
		kp := &kprocs[i].Proc
		if kp.P_stat == darwinSZOMB {
			continue
		}
		pid := int(kp.P_pid)
		if pid <= 0 {
			continue
		}
		comm := cstring(kp.P_comm[:])
		// Kernel P_comm holds the resolved symlink target basename (e.g. "2.1.x"
		// for claude) and does not reflect Node process.title. When P_comm does
		// not already match a known agent, inspect argv[0] via KERN_PROCARGS2
		// for current-user processes to match `ps -axo comm=` parity.
		if matchAgent(comm) == "" && kprocs[i].Eproc.Ucred.Uid == uid {
			if raw, err := unix.SysctlRaw("kern.procargs2", pid); err == nil {
				if argv0 := parseProcArgs2Argv0(raw); argv0 != "" {
					comm = argv0
				}
			}
		}
		if comm == "" {
			continue
		}
		procs = append(procs, Process{
			PID:     pid,
			Command: comm,
		})
	}
	return procs, nil
}

// parseProcArgs2Argv0 extracts argv[0] from macOS KERN_PROCARGS2 layout:
// [4-byte argc][exec_path\0][\0 padding...][argv[0]\0]...
func parseProcArgs2Argv0(raw []byte) string {
	if len(raw) <= 4 {
		return ""
	}
	i := 4
	for i < len(raw) && raw[i] != 0 {
		i++
	}
	for i < len(raw) && raw[i] == 0 {
		i++
	}
	start := i
	for i < len(raw) && raw[i] != 0 {
		i++
	}
	if i <= start {
		return ""
	}
	return string(raw[start:i])
}

func cstring[T ~byte | ~int8](raw []T) string {
	var buf [32]byte
	n := 0
	for _, c := range raw {
		if c == 0 {
			break
		}
		if n < len(buf) {
			buf[n] = byte(c)
			n++
		}
	}
	return string(buf[:n])
}
