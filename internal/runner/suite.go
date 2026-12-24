package runner

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/reporter"
	"github.com/mohammednawas8/kite/internal/spec"
	"github.com/mohammednawas8/kite/internal/verdict"
)

// Suite runs a set of tests and writes the run summary. Each TestRunner owns one device and is one worker: workers take
// tests from a shared queue until it is empty.
type Suite struct {
	Runners   []*TestRunner
	OutputDir string
	Progress  Progress
	// Retries is how many extra runs a test that did not pass gets.
	Retries int
	// Replace is given a runner whose device failed. It returns a runner on a fresh device, or nil when the device is
	// fine or cannot be replaced. Optional.
	Replace func(*TestRunner) *TestRunner
	// Queue defaults to the tests in memory; set a shared one when several machines split the same tests.
	Queue Queue
	// Replan ignores saved plans.
	Replan bool
}

type SuiteResult struct {
	// Runs holds every attempt, in test order.
	Runs []reporter.Run
	// Results holds each test's last attempt, which is its result.
	Results []reporter.Run
}

// ByPriority is the order tests run in: high priority first, otherwise as given.
func ByPriority(tests []*spec.Test) []*spec.Test {
	return slices.SortedStableFunc(slices.Values(tests), func(a, b *spec.Test) int { return int(a.Priority - b.Priority) })
}

func (s *Suite) Run(tests []*spec.Test, platform driver.Platform) (SuiteResult, error) {
	runDir := filepath.Join(s.OutputDir, time.Now().Format("20060102-150405"))
	ordered := ByPriority(tests)
	queue := s.Queue
	if queue == nil {
		queue = &localQueue{waiting: slices.Clone(ordered)}
	}
	var (
		mu           sync.Mutex
		done         = map[string][]reporter.Run{}
		alive        = len(s.Runners)
		replacements int
		wg           sync.WaitGroup
		crashes      = make([]error, len(s.Runners))
	)

	work := func(runner *TestRunner) error {
		for {
			test, err := queue.Next()
			if err != nil || test == nil {
				return err
			}
			var tries []reporter.Run
			// Stop at the first pass; a plan is only regenerated once.
			for len(tries) <= s.Retries && (len(tries) == 0 || tries[len(tries)-1].Verdict != verdict.Passed) {
				mu.Lock()
				othersCanTakeIt := s.Replace != nil || alive > 1 || queue.Shared()
				mu.Unlock()
				// A retry on a device that just failed is wasted when a fresh or another device can take the test.
				if len(tries) > 0 && isDeviceError(tries[len(tries)-1]) && othersCanTakeIt {
					break
				}
				if len(tries) > 0 {
					s.Progress(fmt.Sprintf("  retrying %s (%d of %d)", test.Key, len(tries), s.Retries))
				}
				run, err := runner.Run(test, platform, runDir, s.Replan && len(tries) == 0, len(tries)+1)
				if err != nil {
					return err
				}
				tries = append(tries, run)
			}
			if last := tries[len(tries)-1]; isDeviceError(last) {
				// Capped at one replacement per starting device, so a test that kills every device cannot loop forever.
				var fresh *TestRunner
				if s.Replace != nil {
					mu.Lock()
					replacements++
					allowed := replacements <= len(s.Runners)
					mu.Unlock()
					if allowed {
						fresh = s.Replace(runner)
					}
				}
				if fresh != nil {
					s.Progress(fmt.Sprintf("  %s stopped working: replaced, %s runs again", last.Device, test.Key))
					if err := queue.GiveBack(test); err != nil {
						return err
					}
					runner = fresh
					continue
				}
				// A dead device would turn every remaining test into an infra error within seconds, while the healthy
				// devices are still busy. Give the test back and retire this worker, unless it is the last one anywhere: on
				// a shared queue other machines can still take the test.
				mu.Lock()
				retire := alive > 1 || queue.Shared()
				if alive > 1 {
					alive--
				}
				mu.Unlock()
				if retire {
					s.Progress(fmt.Sprintf("  device problem on %s: %s goes to another device, this one takes no more tests", last.Device, test.Key))
					return queue.GiveBack(test)
				}
			}
			mu.Lock()
			done[test.Key] = tries
			mu.Unlock()
		}
	}
	// A worker that crashes stops; the others still empty the queue, then the crash is reported.
	for i, runner := range s.Runners {
		wg.Go(func() { crashes[i] = work(runner) })
	}
	wg.Wait()

	var result SuiteResult
	passed, flaky := 0, 0
	for _, test := range ordered {
		tries := done[test.Key]
		if len(tries) == 0 {
			continue
		}
		last := tries[len(tries)-1]
		result.Runs, result.Results = append(result.Runs, tries...), append(result.Results, last)
		if last.Verdict == verdict.Passed {
			passed++
			if len(tries) > 1 {
				flaky++
			}
		}
	}
	err := reporter.WriteSummary(runDir, result.Runs)
	retried := ""
	if flaky > 0 {
		retried = fmt.Sprintf(" (%d only after a retry)", flaky)
	}
	s.Progress(fmt.Sprintf("\n%d/%d passed%s. Report: %s", passed, len(result.Results), retried, filepath.Join(runDir, "index.html")))
	return result, errors.Join(append(crashes, err)...)
}

func isDeviceError(run reporter.Run) bool {
	return run.Verdict == verdict.InfraError && slices.ContainsFunc(run.Reasons, func(r string) bool { return strings.HasPrefix(r, deviceError) })
}
