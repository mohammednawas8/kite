package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohammednawas8/kite/internal/reporter"
	"github.com/mohammednawas8/kite/internal/verdict"
)

func TestWorkerCount(t *testing.T) {
	if workerCount(5, 2) != 2 || workerCount(1, 9) != 1 {
		t.Error("never more workers than tests")
	}
}

func TestExitCode(t *testing.T) {
	p, f, i := reporter.Run{Verdict: verdict.Passed}, reporter.Run{Verdict: verdict.Failed}, reporter.Run{Verdict: verdict.InfraError}
	if exitCode([]reporter.Run{p, p}) != 0 || exitCode([]reporter.Run{f, p}) != 1 || exitCode([]reporter.Run{f, i, p}) != 2 {
		t.Error("0 all passed, 1 a test failed, 2 an infra error")
	}
}

func TestCommandLineMistakes(t *testing.T) {
	config := filepath.Join(t.TempDir(), "kite.yaml")
	if err := os.WriteFile(config, []byte("app: {id: a}\ntests_dir: "+t.TempDir()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"fly"}, {"run", "--config"}, {"run", "--paralel", "2"}, {"run", "no-such-test", "--config", config}, {"report", "merge", "--config", config}, {"list", "--config", config, "x"}} {
		_, err := run(args)
		var usage *usageError
		if !errors.As(err, &usage) {
			t.Errorf("%v: %v", args, err)
		}
	}
}
