package reporter

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mohammednawas8/kite/internal/executor"
	"github.com/mohammednawas8/kite/internal/verdict"
)

// Merge turns the result folders of several machines into one: every test folder is copied into out and one summary is
// written over all of them. Used by the last job of a CI run, where each runner uploaded its own results.
//
// expected maps the key of every test that should have run to its name. One that no input holds comes back as an infra
// error, so a runner that died cannot make its tests disappear. Returns each test's result.
func Merge(inputs []string, out string, expected map[string]string, platform string) ([]Run, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	var runs []Run
	for _, root := range inputs {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if depth := strings.Count(rel, string(filepath.Separator)) + 1; d.IsDir() && rel != "." && depth >= 4 {
				return fs.SkipDir
			}
			if d.Name() != "report.json" {
				return nil
			}
			run := Run{Attempt: 1}
			text, err := os.ReadFile(path)
			if err == nil {
				err = json.Unmarshal(text, &run)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			run.Dir = filepath.Dir(path)
			runs = append(runs, run)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	// A test's result is its latest run, so order by start time, not by which runner's folder came first.
	slices.SortStableFunc(runs, func(a, b Run) int {
		return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.StartedAt, b.StartedAt))
	})
	missing := maps.Clone(expected)
	for i := range runs {
		r := &runs[i]
		delete(missing, r.Key)
		target := filepath.Join(out, filepath.Base(r.Dir))
		for n := 2; exists(target); n++ { // The same test ran on two runners.
			target = filepath.Join(out, fmt.Sprintf("%s-run%d", filepath.Base(r.Dir), n))
		}
		if err := os.CopyFS(target, os.DirFS(r.Dir)); err != nil {
			return nil, err
		}
		r.Dir = target
	}
	for _, key := range slices.Sorted(maps.Keys(missing)) {
		run := Run{
			Key: key, Name: missing[key], Platform: platform, Verdict: verdict.InfraError, Plan: "not run", Attempt: 1,
			Reasons: []string{"No runner finished this test: a runner took it and stopped, or none was left to take it"},
			Steps:   []executor.Step{}, Checks: []verdict.Check{}, Hooks: []Hook{}, VideoFiles: []string{},
			Dir: filepath.Join(out, key+"-"+platform+"-not-run"),
		}
		if err := Write(run); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return FinalAttempts(runs), WriteSummary(out, runs)
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }
