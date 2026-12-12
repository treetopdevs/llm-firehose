package procwatch

import (
	"os"
	"testing"
)

func TestDefaultListerFindsCurrentProcess(t *testing.T) {
	procs, err := DefaultLister().List()
	if err != nil {
		t.Fatalf("DefaultLister().List(): %v", err)
	}
	if len(procs) == 0 {
		t.Fatal("DefaultLister returned empty process list")
	}
	myPID := os.Getpid()
	found := false
	for _, p := range procs {
		if p.PID == myPID {
			found = true
			if p.Command == "" {
				t.Fatalf("current process pid %d had empty command", myPID)
			}
			break
		}
	}
	if !found {
		t.Fatalf("current process pid %d not found in %d listed processes", myPID, len(procs))
	}
}
