package reporter

import (
	_ "embed"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mohammednawas8/kite/internal/verdict"
)

var (
	//go:embed style.css
	style string
	//go:embed tabs.js
	tabsScript string
)

// maxEmbeddedLog: a debug build can log tens of megabytes; past this the page gets slow.
const maxEmbeddedLog = 3_000_000

var esc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace

type page struct{ strings.Builder }

func (p *page) add(format string, args ...any) { fmt.Fprintf(p, format, args...) }

func badge(v verdict.Verdict) string { return fmt.Sprintf("<span class='badge %s'>%s</span>", v, v) }

func passed(ok bool) verdict.Verdict {
	if ok {
		return verdict.Passed
	}
	return verdict.Failed
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// minorBadge is an orange count of minor issues: warnings on steps that passed.
func minorBadge(run *Run) string {
	n, s := 0, "s"
	for _, step := range run.Steps {
		n += len(step.Warnings)
	}
	if n == 0 {
		return ""
	}
	if n == 1 {
		s = ""
	}
	return fmt.Sprintf(" <span class='badge WARN'>&#9888; %d minor issue%s</span>", n, s)
}

func attempt(run *Run) string {
	if run.Attempt < 2 {
		return ""
	}
	return fmt.Sprintf(" <span class=meta>attempt %d</span>", run.Attempt)
}

func testPage(run *Run) string {
	p := &page{}
	p.add("<!doctype html><html><head><meta charset=utf-8><title>%s</title><style>%s</style></head><body>", esc(run.Name), style)
	p.add("<h1>%s%s %s%s</h1>", esc(run.Name), attempt(run), badge(run.Verdict), minorBadge(run))
	device := ""
	if run.Device != "" {
		device = " · " + esc(run.Device)
	}
	p.add("<div class=meta><code>%s</code> · %s%s · app %s · ", esc(run.Key), esc(run.Platform), device, esc(or(run.AppVersion, "unknown")))
	p.add("%ds · %d paid model calls · plan: %s · %s</div>", run.Millis/1000, run.ModelCalls, esc(run.Plan), esc(run.StartedAt))
	if len(run.Reasons) > 0 {
		p.add("<h2>Why</h2><ul>")
		for _, r := range run.Reasons {
			p.add("<li>%s</li>", esc(r))
		}
		p.add("</ul>")
	}
	if run.Explanation != "" {
		p.add("<div class=ai><b>AI explanation</b> (advice only, does not affect the result)<br>%s</div>", strings.ReplaceAll(esc(run.Explanation), "\n", "<br>"))
	}
	p.add("<div role=tablist><button role=tab id=tab-run aria-selected=true aria-controls=panel-run>Run</button>")
	p.add("<button role=tab id=tab-instructions aria-selected=false aria-controls=panel-instructions>Instructions</button>")
	p.add("<button role=tab id=tab-logs aria-selected=false aria-controls=panel-logs>Logs</button></div>")
	p.add("<div role=tabpanel id=panel-run aria-labelledby=tab-run>")
	p.runPanel(run)
	p.add("</div><div role=tabpanel id=panel-instructions aria-labelledby=tab-instructions hidden>")
	p.instructionsPanel(run)
	p.add("</div>")
	p.logsPanel(run)
	p.add("<p class=meta>Raw data: <a href='report.json'>report.json</a> · <a href='actions.jsonl'>actions.jsonl</a></p>")
	p.add("<script>%s</script></body></html>", tabsScript)
	return p.String()
}

func (p *page) runPanel(run *Run) {
	// Only real videos: the driver also returns side files such as gesture telemetry.
	var videos []string
	for _, f := range run.VideoFiles {
		if strings.HasSuffix(f, ".mp4") {
			videos = append(videos, filepath.Base(f))
		}
	}
	if len(videos) > 0 {
		p.add("<h2>Video</h2>")
	}
	for _, v := range videos { // more than one only when the parts could not be joined
		p.add("<video controls width=360 src='%s'></video> ", esc(v))
	}
	if len(run.Hooks) > 0 {
		p.add("<h2>Hooks</h2><table><tr><th>When</th><th>Hook</th><th>Result</th><th>Time</th><th>Produced</th></tr>")
		for _, h := range run.Hooks {
			p.add("<tr><td>%s</td><td><code>%s</code></td><td>%s</td><td>%.1fs</td><td>", esc(h.Phase), esc(h.Name), badge(passed(h.OK)), float64(h.Millis)/1000)
			if !h.OK {
				p.add("%s", esc(h.Message))
			} else if len(h.Output) == 0 {
				p.add("<span class=meta>nothing</span>")
			} else {
				for _, k := range slices.Sorted(maps.Keys(h.Output)) {
					p.add("<code>%s</code> = %s<br>", esc(k), esc(h.Output[k]))
				}
			}
			p.add("</td></tr>")
		}
		p.add("</table>")
	}
	p.add("<h2>Steps</h2><table><tr><th>#</th><th>Step</th><th>Actions</th><th>Score</th><th>Result</th><th>Before</th><th>After</th></tr>")
	for i := range run.Steps {
		s := &run.Steps[i]
		class := ""
		if s.Verdict != verdict.Passed {
			class = " class=failed-step"
		}
		p.add("<tr id='step-%d'%s><td>%d</td><td><b>%s</b><br><span class=meta>Expect: %s</span>", s.Index, class, s.Index, esc(s.Goal), esc(s.ExpectedOutcome))
		if s.Verdict != verdict.Passed {
			p.add("<div class=major><b>Major:</b> %s</div>", esc(s.Problem()))
		} else if s.Note != "" {
			p.add("<br><i>%s</i>", esc(s.Note))
		}
		for _, w := range s.Warnings {
			p.add("<div class=minor role=note><b>&#9888; Minor:</b> %s</div>", esc(w))
		}
		if len(videos) > 0 && s.VideoOffset != nil {
			p.add("<br><a href='%s#t=%.1f'>video at %.1fs</a>", esc(videos[0]), *s.VideoOffset, *s.VideoOffset)
		}
		p.add("</td><td><ul>")
		for _, a := range s.Actions {
			p.add("<li>%s → %s<br><span class=meta>%s · conf %.2f", esc(a.Description), esc(a.Result), esc(a.Model), a.Confidence)
			if a.Escalated {
				p.add(" · escalated")
			}
			p.add("</span></li>")
		}
		score := "-"
		if s.Probability != nil {
			score = fmt.Sprintf("%.2f", *s.Probability)
		}
		p.add("</ul></td><td>%s<br><span class=meta>%s</span>", score, esc(s.ScoredBy))
		if s.ScoreReasoning != "" {
			p.add("<br><span class=meta>%s</span>", esc(s.ScoreReasoning))
		}
		p.add("</td><td>%s", badge(s.Verdict))
		if len(s.Warnings) > 0 {
			p.add("<br><span class='badge WARN'>&#9888; %d minor</span>", len(s.Warnings))
		}
		p.add("</td><td>%s</td><td>%s</td></tr>", shot(s.BeforeScreenshot), shot(s.AfterScreenshot))
	}
	p.add("</table>")
	if len(run.Checks) > 0 {
		p.add("<h2>Backend checks</h2><table><tr><th>Hook</th><th>Result</th><th>Details</th></tr>")
		for _, c := range run.Checks {
			p.add("<tr><td><code>%s</code></td><td>%s</td><td>%s</td></tr>", esc(c.Hook), badge(passed(c.Passed)), esc(or(strings.Join(c.Mismatches, "; "), "all expectations met")))
		}
		p.add("</table>")
	}
}

func shot(path string) string {
	if path == "" {
		return "-"
	}
	return fmt.Sprintf("<a href='%s'><img src='%s'></a>", path, path)
}

func (p *page) instructionsPanel(run *Run) {
	p.add("<h2>Instructions</h2>")
	lines := lineBreak.Split(run.Instructions, -1)
	var culprit []int
	failed := run.failedStep()
	if failed != nil {
		culprit = instructionLines(lines, failed.Goal+" "+failed.ExpectedOutcome)
	}
	if len(culprit) > 0 {
		how := "stopped"
		if failed.Verdict == verdict.Failed {
			how = "failed"
		}
		p.add("<p class=meta>The part in red is what step %d was carrying out when it %s. Click it to jump to that step.</p>", failed.Index, how)
	}
	p.add("<pre class=instructions>")
	for i, line := range lines {
		if slices.Contains(culprit, i) {
			p.add("<a class=failpart href='#step-%d' data-step='%d' title='Go to step %d'>%s</a>\n", failed.Index, failed.Index, failed.Index, esc(line))
		} else {
			p.add("%s\n", esc(line))
		}
	}
	p.add("</pre>")
}

// logsPanel shows the device's own logs (logcat or the iOS system log), not Kite's run log.
func (p *page) logsPanel(run *Run) {
	p.add("<div role=tabpanel id=panel-logs aria-labelledby=tab-logs hidden data-title='%s' data-key='%s' ", esc(run.Name), esc(run.Key))
	p.add("data-verdict='%s' data-started='%s'><h2>Device logs</h2>", run.Verdict, esc(run.StartedAt))
	raw, err := os.ReadFile(filepath.Join(run.Dir, "device.log"))
	link := ""
	if err != nil {
		p.add("<p class=meta>No device logs were captured for this run.</p>")
	} else {
		link = "<a href='device.log'>device.log</a> · "
		log := string(raw)
		p.add("<div class=logbar><input id=log-search type=search placeholder='Search the device logs' aria-label='Search the device logs'> ")
		p.add("<span id=log-count class=meta aria-live=polite></span> ")
		p.add("<button id=log-download type=button title='Saves the lines shown below as a Markdown file'>Download .md</button></div>")
		if len(log) > maxEmbeddedLog {
			log = log[len(log)-maxEmbeddedLog:]
			log = log[strings.Index(log, "\n")+1:]
			p.add("<p class=meta>Only the last %d MB is shown here; the complete log is in <a href='device.log'>device.log</a>.</p>", maxEmbeddedLog/1_000_000)
		}
		p.add("<pre id=log-view class=instructions></pre>")
		// A hidden textarea carries the raw text to the script without any escaping surprises.
		p.add("<textarea id=log-data hidden>%s</textarea>", esc(strings.ToValidUTF8(log, "\uFFFD")))
	}
	p.add("<p class=meta>Files: %s<a href='run.log'>run.log</a> (Kite's own log of the run)</p></div>", link)
}

func summaryPage(dir string, runs []Run) string {
	p := &page{}
	results := FinalAttempts(runs)
	ok, retried, devices := 0, 0, map[string]bool{}
	for _, r := range results {
		if r.Verdict == verdict.Passed {
			ok++
			if r.Attempt > 1 {
				retried++
			}
		}
	}
	for _, r := range runs {
		if r.Device != "" {
			devices[r.Device] = true
		}
	}
	p.add("<!doctype html><html><head><meta charset=utf-8><title>Kite run</title><style>%s</style></head><body>", style)
	p.add("<h1>Kite run: %d / %d passed", ok, len(results))
	if retried > 0 {
		p.add(" <span class=meta>(%d only after a retry)</span>", retried)
	}
	column := ""
	if len(devices) > 1 {
		column = "<th>Device</th>"
	}
	p.add("</h1><table><tr><th>Test</th>%s<th>Result</th><th>Time</th><th>Reason</th></tr>", column)
	for i := range runs {
		r := &runs[i]
		link, err := filepath.Rel(dir, r.Dir)
		if err != nil {
			link = r.Dir
		}
		p.add("<tr><td><a href='%s/report.html'>%s</a>%s<br><code>%s</code></td>", esc(filepath.ToSlash(link)), esc(r.Name), attempt(r), esc(r.Key))
		if column != "" {
			p.add("<td>%s</td>", esc(r.Device))
		}
		reason := ""
		if len(r.Reasons) > 0 {
			reason = r.Reasons[0]
		}
		p.add("<td>%s%s</td><td>%ds</td><td>%s</td></tr>", badge(r.Verdict), minorBadge(r), r.Millis/1000, esc(reason))
	}
	p.add("</table></body></html>")
	return p.String()
}
