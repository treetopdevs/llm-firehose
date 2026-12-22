package main

import (
	"io"
	"os"
	"testing"
)

func TestMainDispatchesT3Thread(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("T3CODE_HOME", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	args, stdout := os.Args, os.Stdout
	defer func() { os.Args, os.Stdout = args, stdout }()
	os.Args, os.Stdout = []string{"firehose", "t3", "thread", "22222222"}, w
	main()
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil || string(out) != "no T3 thread found for session 22222222\n" {
		t.Fatalf("%q %v", out, err)
	}
}
