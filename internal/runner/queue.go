package runner

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mohammednawas8/kite/internal/spec"
)

// Queue is where workers get their next test.
type Queue interface {
	// Shared is true when other machines take tests from the same queue.
	Shared() bool
	// Next is the next test nobody has taken, or nil when none are left.
	Next() (*spec.Test, error)
	// GiveBack returns a test whose device failed, so another worker can run it.
	GiveBack(*spec.Test) error
}

type localQueue struct {
	mu      sync.Mutex
	waiting []*spec.Test
}

func (q *localQueue) Shared() bool { return false }

func (q *localQueue) Next() (*spec.Test, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		return nil, nil
	}
	test := q.waiting[0]
	q.waiting = q.waiting[1:]
	return test, nil
}

func (q *localQueue) GiveBack(test *spec.Test) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiting = append(q.waiting, test)
	return nil
}

// GitRefQueue is shared by the runners of one GitHub Actions run, with no service of its own. Every runner has the same
// test list (same commit); a runner takes a test by creating the git ref refs/kite/<run>/<test key>. GitHub creates a
// ref atomically and refuses a second one with the same name, so exactly one runner gets each test. The refs are not
// branches or tags and do not show in the GitHub UI; the workflow's last job deletes them.
//
// shortcut: a runner that dies keeps its claim, so its test is reported as never finished; move to a queue with claim
// timeouts when runners die often enough to matter.
type GitRefQueue struct {
	Tests                               []*spec.Test
	APIURL, Repository, SHA, Run, Token string

	mu        sync.Mutex
	givenBack map[string]bool
}

// GitRefQueueFromEnv reads the variables GitHub Actions sets on every runner. The token needs `contents: write`.
func GitRefQueueFromEnv(tests []*spec.Test) (*GitRefQueue, error) {
	q := &GitRefQueue{Tests: tests, APIURL: "https://api.github.com"}
	if url := os.Getenv("GITHUB_API_URL"); url != "" {
		q.APIURL = strings.TrimRight(url, "/")
	}
	for name, field := range map[string]*string{"GITHUB_REPOSITORY": &q.Repository, "GITHUB_SHA": &q.SHA, "GITHUB_RUN_ID": &q.Run, "GITHUB_TOKEN": &q.Token} {
		if *field = os.Getenv(name); *field == "" {
			return nil, fmt.Errorf("--queue github needs %s; it is set inside GitHub Actions (pass GITHUB_TOKEN to the step)", name)
		}
	}
	attempt := os.Getenv("GITHUB_RUN_ATTEMPT")
	if attempt == "" {
		attempt = "1"
	}
	q.Run += "-" + attempt // A re-run of failed jobs is a new attempt with a clean queue.
	return q, nil
}

func (q *GitRefQueue) Shared() bool { return true }

func (q *GitRefQueue) Next() (*spec.Test, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	taken, err := q.claimed()
	if err != nil {
		return nil, err
	}
	for _, test := range q.Tests {
		// A test this runner gave back failed on its device; leave it for the other runners.
		if taken[test.Key] || q.givenBack[test.Key] {
			continue
		}
		body, _ := json.Marshal(map[string]string{"ref": q.ref(test.Key), "sha": q.SHA})
		status, reply, err := q.send("POST", "refs", string(body))
		switch {
		case err != nil:
			return nil, err
		case status == http.StatusCreated:
			return test, nil
		case status != http.StatusUnprocessableEntity: // 422 "Reference already exists": another runner was first.
			return nil, fmt.Errorf("test queue: GitHub answered %d to a claim: %.300s", status, reply)
		}
	}
	return nil, nil
}

func (q *GitRefQueue) GiveBack(test *spec.Test) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.givenBack == nil {
		q.givenBack = map[string]bool{}
	}
	q.givenBack[test.Key] = true
	_, _, err := q.send("DELETE", q.ref(test.Key), "")
	return err
}

func (q *GitRefQueue) ref(key string) string { return "refs/kite/" + q.Run + "/" + key }

func (q *GitRefQueue) claimed() (map[string]bool, error) {
	const perPage = 100
	keys := map[string]bool{}
	for page := 1; ; page++ {
		status, reply, err := q.send("GET", fmt.Sprintf("matching-refs/kite/%s/?per_page=%d&page=%d", q.Run, perPage, page), "")
		if err != nil {
			return nil, err
		}
		var refs []struct{ Ref string }
		if status != http.StatusOK || json.Unmarshal([]byte(reply), &refs) != nil {
			return nil, fmt.Errorf("test queue: GitHub answered %d to the list of claims: %.300s", status, reply)
		}
		for _, r := range refs {
			keys[strings.TrimPrefix(r.Ref, q.ref(""))] = true
		}
		if len(refs) < perPage {
			return keys, nil
		}
	}
}

var githubClient = &http.Client{Timeout: 30 * time.Second}

func (q *GitRefQueue) send(method, path, body string) (int, string, error) {
	var last error
	for attempt := range 3 {
		time.Sleep(time.Duration(attempt) * time.Second)
		req, err := http.NewRequest(method, fmt.Sprintf("%s/repos/%s/git/%s", q.APIURL, q.Repository, path), strings.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+q.Token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := githubClient.Do(req)
		if err != nil {
			last = err
			continue
		}
		reply, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil && resp.StatusCode < 500 {
			return resp.StatusCode, string(reply), nil
		}
		if last = err; err == nil {
			last = fmt.Errorf("GitHub answered %d", resp.StatusCode)
		}
	}
	return 0, "", fmt.Errorf("test queue: could not reach GitHub: %w", last)
}
