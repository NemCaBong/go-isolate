//go:build linux && integration

package isolate_test

import (
	"context"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/NemCaBong/go-isolate"
)

func TestSandboxPipe(t *testing.T) {
	id, err := strconv.Atoi(os.Getenv("ISOLATE_TEST_BOX"))
	if err != nil {
		t.Skip("set ISOLATE_TEST_BOX to an unused sandbox ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := isolate.New().BoxID(id).Stdout("out").Stderr("err").TimeLimit(2).WallTimeLimit(4).Exec()
	if _, err := e.Init(ctx); err != nil {
		t.Fatal(err)
	}
	defer e.Cleanup(context.Background())
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	e.ApplyOptions(isolate.WithExtraFiles(w))
	res, err := e.Run(ctx, "/bin/sh", "-c", "printf debug; printf diagnostic >&2; printf answer >&3")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil || res.ExitCode != 0 || res.Stdout != "debug" || res.Stderr != "diagnostic" {
		t.Fatalf("result %+v err %v", res, err)
	}
	got, err := io.ReadAll(r)
	if err != nil || string(got) != "answer" {
		t.Fatalf("got %q err %v", got, err)
	}
}
