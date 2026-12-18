//go:build linux

package isolate_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/NemCaBong/go-isolate"
)

func TestExtraFiles(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/fake-isolate"
	// Exercise descriptor inheritance across a real exec, without requiring setuid.
	err := os.WriteFile(path, []byte(`#!/bin/sh
case " $* " in
 *" --run "*) printf a >&3; printf b >&4 ;;
 *) if [ -e /proc/self/fd/3 ]; then echo leak >&3; fi; echo /tmp ;;
esac
`), 0700)
	if err != nil {
		t.Fatal(err)
	}
	b := isolate.New().IsolatePath(path)
	e := b.Exec()
	files := make([]*os.File, 2)
	for i := range files {
		f, err := os.CreateTemp(dir, "fd")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		files[i] = f
	}
	e.ApplyOptions(isolate.WithExtraFiles(files...))
	ctx := context.Background()
	if _, err := e.Init(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := e.Run(ctx, "program")
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("run: %+v %v", result, err)
	}
	e.Cleanup(ctx)
	for i, f := range files {
		data, err := os.ReadFile(f.Name())
		if err != nil || string(data) != string("ab"[i]) {
			t.Fatalf("fd %d: %q %v", 3+i, data, err)
		}
		if _, err := f.Stat(); err != nil {
			t.Fatal(err)
		}
	}
	check := func(cmd *isolate.Command, want int) {
		t.Helper()
		if strings.Count(cmd.String(), "--inherit-fds") != want {
			t.Fatal(cmd)
		}
	}
	check(e.BuildRun("app"), 1)
	check(b.BuildRun("app"), 0)
	e.ApplyOptions(isolate.WithExtraFiles())
	check(e.BuildRun("app"), 0)
	b.InheritFDs()
	e.ApplyOptions(isolate.WithExtraFiles(files...))
	check(e.BuildRun("app"), 1)
	e.ApplyOptions(isolate.WithExtraFiles())
	check(e.BuildRun("app"), 1)
}
