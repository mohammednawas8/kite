package dev.kite.reporter

import com.fasterxml.jackson.databind.ObjectMapper
import com.fasterxml.jackson.databind.SerializationFeature
import dev.kite.executor.StepResult
import dev.kite.models.Explainer
import dev.kite.models.FailureContext
import dev.kite.driver.Screen
import dev.kite.spec.CheckResult
import dev.kite.verdict.StepVerdict
import dev.kite.verdict.TestVerdict
import java.nio.file.Files
import java.nio.file.Path

/** Everything that happened in one test run. Written as report.json and report.html in [dir]. */
data class TestRun(
    val key: String,
    val name: String,
    val instructions: String,
    val platform: String,
    val appVersion: String?,
    val verdict: TestVerdict,
    val reasons: List<String>,
    val steps: List<StepResult>,
    val checks: List<CheckResult>,
    /** Setup hooks, then teardown hooks, in the order they ran. */
    val hooks: List<HookReport>,
    val plan: String,
    val startedAt: String,
    val durationMillis: Long,
    val modelCalls: Int,
    val videoFiles: List<String>,
    val explanation: String?,
    val dir: String,
    /** 1 for the first run of a test, 2 and up for retries. */
    val attempt: Int = 1,
    /** The device the test ran on: an emulator id in a parallel run, else the configured name. */
    val device: String? = null,
)

/** The last attempt of each test, in first-run order. */
internal fun finalAttempts(runs: List<TestRun>): List<TestRun> = runs.groupBy { it.key }.values.map { it.last() }

/** One hook run: whether it worked and what it produced. Secret values arrive already shortened. */
data class HookReport(
    val phase: String,
    val name: String,
    val ok: Boolean,
    val message: String,
    val output: Map<String, String>,
    val durationMillis: Long,
)

class Reporter(private val explainer: Explainer?) {
    private val mapper = ObjectMapper().enable(SerializationFeature.INDENT_OUTPUT)

    /** Adds a plain-language explanation to a failed run. The explanation is advice; it never changes the verdict. */
    fun explain(run: TestRun, lastScreen: Screen?): TestRun {
        val explainer = explainer
        if (run.verdict == TestVerdict.PASSED || explainer == null) return run
        val failed = run.steps.firstOrNull { it.verdict != StepVerdict.PASSED }
        val text = runCatching {
            explainer.explain(
                FailureContext(
                    testName = run.name,
                    instructions = run.instructions,
                    failedStepGoal = failed?.goal,
                    failedStepExpected = failed?.expectedOutcome,
                    stepSummaries = run.steps.map { s -> "${s.index}. ${s.goal}: ${s.verdict.name.lowercase()}${s.note?.let { " ($it)" }.orEmpty()}" },
                    checkFailures = run.checks.filterNot { it.passed }.flatMap { c -> c.mismatches.map { "${c.hook}: $it" } },
                    lastScreen = lastScreen?.render(),
                    lastScreenshot = lastScreen?.screenshot,
                ),
            )
        }.getOrElse { "Could not generate an explanation: ${it.message}" }
        return run.copy(explanation = text)
    }

    fun write(run: TestRun) {
        val dir = Path.of(run.dir)
        Files.createDirectories(dir)
        mapper.writeValue(dir.resolve("report.json").toFile(), run)
        Files.writeString(dir.resolve("report.html"), Html.test(run))
    }

    /** Writes summary.json and index.html for all tests in a run. */
    fun writeSummary(runDir: Path, runs: List<TestRun>) {
        Files.createDirectories(runDir)
        // [runs] lists every attempt; a test's result is its last attempt.
        val results = finalAttempts(runs)
        val summary = mapOf(
            "total" to results.size,
            "passed" to results.count { it.verdict == TestVerdict.PASSED },
            "failed" to results.count { it.verdict == TestVerdict.FAILED },
            "infraErrors" to results.count { it.verdict == TestVerdict.INFRA_ERROR },
            "passedAfterRetry" to results.count { it.verdict == TestVerdict.PASSED && it.attempt > 1 },
            "tests" to runs.map { mapOf("key" to it.key, "attempt" to it.attempt, "device" to it.device, "verdict" to it.verdict.name, "durationMillis" to it.durationMillis, "reasons" to it.reasons) },
        )
        mapper.writeValue(runDir.resolve("summary.json").toFile(), summary)
        Files.writeString(runDir.resolve("index.html"), Html.summary(runDir, runs))
    }
}

/**
 * Finds which lines of a test's instructions a plan step came from, by shared words.
 * shortcut: word overlap, since plans don't record their source lines; have the planner store them when this picks wrong.
 */
internal object InstructionMatch {
    private val STOP = setOf("the", "and", "then", "that", "this", "with", "for", "from", "into", "screen", "displayed", "tap", "verify", "appears", "its", "not", "are", "was", "if", "is", "it", "on", "of", "to", "in", "a", "an", "or", "by", "at", "as", "be")

    private fun words(text: String): Set<String> =
        Regex("[A-Za-z0-9]+").findAll(text.lowercase()).map { it.value }.filter { it.length > 1 && it !in STOP }.toSet()

    /** Indexes of the best-matching instruction lines: the top one, plus any nearly as good (at most three). */
    fun linesFor(instructions: String, stepText: String): Set<Int> {
        val wanted = words(stepText)
        val scored = instructions.lines().mapIndexed { i, line ->
            val w = words(line)
            // Shared words, discounted for long lines so a paragraph doesn't win on size alone.
            i to if (w.isEmpty()) 0.0 else (w intersect wanted).size / Math.sqrt(w.size.toDouble())
        }
        val best = scored.maxOfOrNull { it.second } ?: return emptySet()
        if (best < 1.0) return emptySet()
        return scored.filter { it.second >= best * 0.85 }.sortedByDescending { it.second }.take(3).map { it.first }.toSet()
    }
}

internal object Html {
    private fun esc(s: String?) = s.orEmpty().replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;").replace("\"", "&quot;")

    private const val STYLE = """
        body{font:14px/1.5 -apple-system,Segoe UI,Roboto,sans-serif;margin:24px;color:#1d1d1f;max-width:1200px}
        h1{font-size:20px;margin:0 0 4px} h2{font-size:16px;margin:24px 0 8px}
        .meta{color:#666} .badge{display:inline-block;padding:2px 10px;border-radius:12px;font-weight:600;font-size:12px}
        .PASSED{background:#e3f6e8;color:#1a7f37} .FAILED{background:#fde8e8;color:#b42318} .INFRA_ERROR,.UNCERTAIN{background:#fff4e0;color:#9a5b00}
        table{border-collapse:collapse;width:100%} th,td{border-bottom:1px solid #eee;padding:8px;text-align:left;vertical-align:top}
        th{font-size:12px;color:#666;font-weight:600} img{max-width:140px;border:1px solid #ddd;border-radius:6px}
        .ai{background:#f4f6fb;border-left:3px solid #7a8bd1;padding:10px 14px;margin:12px 0} ul{margin:4px 0;padding-left:18px}
        code{background:#f3f3f3;padding:1px 4px;border-radius:4px}
        [role=tablist]{display:flex;gap:4px;border-bottom:1px solid #ddd;margin-top:20px}
        [role=tab]{font:inherit;font-weight:600;padding:8px 16px;border:0;border-bottom:2px solid transparent;background:none;color:#666;cursor:pointer}
        [role=tab][aria-selected=true]{color:#1d1d1f;border-bottom-color:#7a8bd1} [role=tab]:focus-visible{outline:2px solid #7a8bd1}
        .WARN{background:#fff0d9;color:#8a4b00} .minor{background:#fff0d9;color:#8a4b00;border-left:3px solid #f59e0b;padding:4px 8px;margin-top:6px;border-radius:3px}
        .major{background:#fde8e8;color:#b42318;border-left:3px solid #b42318;padding:4px 8px;margin-top:6px;border-radius:3px}
        .failed-step{background:#fff5f5} .failed-step.flash{outline:2px solid #b42318}
        .failpart{color:#b42318;background:#fde8e8;text-decoration:none;border-radius:3px;cursor:pointer} .failpart:hover{text-decoration:underline}
        .logbar{display:flex;gap:12px;align-items:center;margin:8px 0} #log-search{flex:1;max-width:420px;font:inherit;padding:6px 10px;border:1px solid #ccc;border-radius:6px}
        #log-download{font:inherit;font-weight:600;padding:6px 14px;border:1px solid #7a8bd1;border-radius:6px;background:#f4f6fb;cursor:pointer}
        #log-view{max-height:70vh;overflow:auto} mark{background:#ffe58a}
        .instructions{white-space:pre-wrap;font:13px/1.6 ui-monospace,Menlo,monospace;background:#f7f7f8;padding:16px;border-radius:8px}
    """

    /** A debug build can log tens of megabytes; past this the page gets slow. */
    private const val MAX_EMBEDDED_LOG = 3_000_000

    private const val TABS_SCRIPT = """
        const tabs=[...document.querySelectorAll('[role=tab]')];
        const show=t=>tabs.forEach(o=>{const on=o===t;o.setAttribute('aria-selected',on);
          document.getElementById(o.getAttribute('aria-controls')).hidden=!on});
        tabs.forEach(t=>t.onclick=()=>show(t));
        const linked=tabs.find(t=>'#'+t.id.replace('tab-','')===location.hash);if(linked)show(linked);
        document.querySelectorAll('.failpart').forEach(a=>a.onclick=e=>{e.preventDefault();show(tabs[0]);
          const row=document.getElementById('step-'+a.dataset.step);if(!row)return;
          row.scrollIntoView({block:'center'});row.classList.add('flash');setTimeout(()=>row.classList.remove('flash'),2500)});
        const logData=document.getElementById('log-data');
        if(logData){
          const lines=logData.value.split('\n'),view=document.getElementById('log-view'),count=document.getElementById('log-count'),
            box=document.getElementById('log-search'),panel=document.getElementById('panel-logs'),MAX=5000;
          const esc=t=>t.replace(/&/g,'&amp;').replace(/</g,'&lt;');
          const mark=(line,q)=>{let out='',low=line.toLowerCase(),i=0,j;
            while((j=low.indexOf(q,i))>=0){out+=esc(line.slice(i,j))+'<mark>'+esc(line.slice(j,j+q.length))+'</mark>';i=j+q.length}
            return out+esc(line.slice(i))};
          let shown=lines;
          const render=()=>{const q=box.value.trim().toLowerCase();
            shown=q?lines.filter(l=>l.toLowerCase().includes(q)):lines;
            view.innerHTML=shown.slice(0,MAX).map(l=>q?mark(l,q):esc(l)).join('\n');
            count.textContent=(q?shown.length+' of '+lines.length+' lines match':lines.length+' lines')+(shown.length>MAX?' (first '+MAX+' shown; the download has them all)':'')};
          let timer;box.oninput=()=>{clearTimeout(timer);timer=setTimeout(render,150)};
          render();
          document.getElementById('log-download').onclick=()=>{const q=box.value.trim(),d=panel.dataset,fence='````';
            const md='# Device logs: '+d.title+'\n\n- Test: `'+d.key+'`\n- Result: '+d.verdict+'\n- Run started: '+d.started+
              '\n- Lines: '+shown.length+(q?' of '+lines.length+' (search: "'+q+'")':'')+'\n\n'+fence+'text\n'+shown.join('\n')+'\n'+fence+'\n';
            const a=document.createElement('a');a.href=URL.createObjectURL(new Blob([md],{type:'text/markdown'}));
            a.download=d.key+'-device-logs.md';document.body.appendChild(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(a.href),1000)};
        }
    """

    /** An orange count of minor issues: warnings on steps that passed. */
    private fun minorBadge(run: TestRun): String {
        val n = run.steps.sumOf { it.warnings.size }
        return if (n == 0) "" else " <span class='badge WARN'>&#9888; $n minor issue${if (n == 1) "" else "s"}</span>"
    }

    fun test(run: TestRun): String = buildString {
        // Only real videos: the recorder also returns side files such as gesture telemetry.
        val videos = run.videoFiles.map { Path.of(it).fileName.toString() }.filter { it.endsWith(".mp4") }
        val video = videos.firstOrNull()
        append("<!doctype html><html><head><meta charset=utf-8><title>${esc(run.name)}</title><style>$STYLE</style></head><body>")
        append("<h1>${esc(run.name)}${if (run.attempt > 1) " <span class=meta>attempt ${run.attempt}</span>" else ""} <span class='badge ${run.verdict}'>${run.verdict}</span>${minorBadge(run)}</h1>")
        append("<div class=meta><code>${esc(run.key)}</code> · ${esc(run.platform)}${run.device?.let { " · " + esc(it) }.orEmpty()} · app ${esc(run.appVersion ?: "unknown")} · ")
        append("${run.durationMillis / 1000}s · ${run.modelCalls} paid model calls · plan: ${esc(run.plan)} · ${esc(run.startedAt)}</div>")
        if (run.reasons.isNotEmpty()) {
            append("<h2>Why</h2><ul>"); run.reasons.forEach { append("<li>${esc(it)}</li>") }; append("</ul>")
        }
        run.explanation?.let {
            append("<div class=ai><b>AI explanation</b> (advice only, does not affect the result)<br>${esc(it).replace("\n", "<br>")}</div>")
        }
        append("<div role=tablist><button role=tab id=tab-run aria-selected=true aria-controls=panel-run>Run</button>")
        append("<button role=tab id=tab-instructions aria-selected=false aria-controls=panel-instructions>Instructions</button>")
        append("<button role=tab id=tab-logs aria-selected=false aria-controls=panel-logs>Logs</button></div>")
        append("<div role=tabpanel id=panel-run aria-labelledby=tab-run>")
        if (videos.isNotEmpty()) append("<h2>Video</h2>")
        videos.forEach { append("<video controls width=360 src='${esc(it)}'></video> ") } // more than one only when the parts could not be joined
        if (run.hooks.isNotEmpty()) {
            append("<h2>Hooks</h2><table><tr><th>When</th><th>Hook</th><th>Result</th><th>Time</th><th>Produced</th></tr>")
            run.hooks.forEach { h ->
                val v = if (h.ok) "PASSED" else "FAILED"
                append("<tr><td>${esc(h.phase)}</td><td><code>${esc(h.name)}</code></td><td><span class='badge $v'>$v</span></td>")
                append("<td>%.1fs</td><td>".format(h.durationMillis / 1000.0))
                if (!h.ok) append(esc(h.message))
                else if (h.output.isEmpty()) append("<span class=meta>nothing</span>")
                else h.output.forEach { (k, value) -> append("<code>${esc(k)}</code> = ${esc(value)}<br>") }
                append("</td></tr>")
            }
            append("</table>")
        }
        append("<h2>Steps</h2><table><tr><th>#</th><th>Step</th><th>Actions</th><th>Score</th><th>Result</th><th>Before</th><th>After</th></tr>")
        run.steps.forEach { s ->
            append("<tr id='step-${s.index}'${if (s.verdict != StepVerdict.PASSED) " class=failed-step" else ""}><td>${s.index}</td><td><b>${esc(s.goal)}</b><br><span class=meta>Expect: ${esc(s.expectedOutcome)}</span>")
            if (s.verdict != StepVerdict.PASSED) append("<div class=major><b>Major:</b> ${esc(s.note ?: s.scoreReasoning ?: "expected outcome not reached")}</div>")
            else s.note?.let { append("<br><i>${esc(it)}</i>") }
            s.warnings.forEach { append("<div class=minor role=note><b>&#9888; Minor:</b> ${esc(it)}</div>") }
            if (video != null && s.videoOffsetSeconds != null) append("<br><a href='${esc(video)}#t=${"%.1f".format(s.videoOffsetSeconds)}'>video at ${"%.1f".format(s.videoOffsetSeconds)}s</a>")
            append("</td><td><ul>")
            s.actions.forEach { a ->
                append("<li>${esc(a.description)} → ${esc(a.result)}<br><span class=meta>${esc(a.model)}")
                a.confidence?.let { append(" · conf %.2f".format(it)) }
                if (a.escalated) append(" · escalated")
                append("</span></li>")
            }
            append("</ul></td><td>${s.probability?.let { "%.2f".format(it) } ?: "-"}<br><span class=meta>${esc(s.scoredBy)}</span>")
            s.scoreReasoning?.let { append("<br><span class=meta>${esc(it)}</span>") }
            append("</td><td><span class='badge ${s.verdict}'>${s.verdict}</span>${if (s.warnings.isNotEmpty()) "<br><span class='badge WARN'>&#9888; ${s.warnings.size} minor</span>" else ""}</td>")
            append("<td>${s.beforeScreenshot?.let { "<a href='$it'><img src='$it'></a>" } ?: "-"}</td>")
            append("<td>${s.afterScreenshot?.let { "<a href='$it'><img src='$it'></a>" } ?: "-"}</td></tr>")
        }
        append("</table>")
        if (run.checks.isNotEmpty()) {
            append("<h2>Backend checks</h2><table><tr><th>Hook</th><th>Result</th><th>Details</th></tr>")
            run.checks.forEach { c ->
                val v = if (c.passed) "PASSED" else "FAILED"
                append("<tr><td><code>${esc(c.hook)}</code></td><td><span class='badge $v'>$v</span></td><td>${esc(c.mismatches.joinToString("; ").ifEmpty { "all expectations met" })}</td></tr>")
            }
            append("</table>")
        }
        append("</div><div role=tabpanel id=panel-instructions aria-labelledby=tab-instructions hidden>")
        append("<h2>Instructions</h2>")
        val failed = run.steps.firstOrNull { it.verdict != StepVerdict.PASSED }
        val culprit = failed?.let { InstructionMatch.linesFor(run.instructions, "${it.goal} ${it.expectedOutcome}") }.orEmpty()
        if (failed != null && culprit.isNotEmpty()) {
            append("<p class=meta>The part in red is what step ${failed.index} was carrying out when it ${if (failed.verdict == StepVerdict.FAILED) "failed" else "stopped"}. Click it to jump to that step.</p>")
        }
        append("<pre class=instructions>")
        run.instructions.lines().forEachIndexed { i, line ->
            if (failed != null && i in culprit) append("<a class=failpart href='#step-${failed.index}' data-step='${failed.index}' title='Go to step ${failed.index}'>${esc(line)}</a>\n")
            else append(esc(line)).append('\n')
        }
        append("</pre></div>")
        // The Logs tab shows the device's own logs (logcat or the iOS system log), not Kite's run log.
        val deviceLog = runCatching { Files.readString(Path.of(run.dir).resolve("device.log")) }.getOrNull()
        append("<div role=tabpanel id=panel-logs aria-labelledby=tab-logs hidden data-title='${esc(run.name)}' data-key='${esc(run.key)}' ")
        append("data-verdict='${run.verdict}' data-started='${esc(run.startedAt)}'><h2>Device logs</h2>")
        if (deviceLog == null) {
            append("<p class=meta>No device logs were captured for this run.</p>")
        } else {
            val trimmed = deviceLog.length > MAX_EMBEDDED_LOG
            append("<div class=logbar><input id=log-search type=search placeholder='Search the device logs' aria-label='Search the device logs'> ")
            append("<span id=log-count class=meta aria-live=polite></span> ")
            append("<button id=log-download type=button title='Saves the lines shown below as a Markdown file'>Download .md</button></div>")
            if (trimmed) append("<p class=meta>Only the last ${MAX_EMBEDDED_LOG / 1_000_000} MB is shown here; the complete log is in <a href='device.log'>device.log</a>.</p>")
            append("<pre id=log-view class=instructions></pre>")
            // A hidden textarea carries the raw text to the script without any escaping surprises.
            append("<textarea id=log-data hidden>${esc(if (trimmed) deviceLog.takeLast(MAX_EMBEDDED_LOG).substringAfter('\n') else deviceLog)}</textarea>")
        }
        append("<p class=meta>Files: ${if (deviceLog != null) "<a href='device.log'>device.log</a> · " else ""}<a href='run.log'>run.log</a> (Kite's own log of the run)</p></div>")
        append("<p class=meta>Raw data: <a href='report.json'>report.json</a> · <a href='actions.jsonl'>actions.jsonl</a></p>")
        append("<script>$TABS_SCRIPT</script></body></html>")
    }

    fun summary(runDir: Path, runs: List<TestRun>): String = buildString {
        append("<!doctype html><html><head><meta charset=utf-8><title>Kite run</title><style>$STYLE</style></head><body>")
        val results = finalAttempts(runs)
        val passed = results.count { it.verdict == TestVerdict.PASSED }
        val retried = results.count { it.verdict == TestVerdict.PASSED && it.attempt > 1 }
        val devices = runs.mapNotNull { it.device }.distinct().size > 1
        append("<h1>Kite run: $passed / ${results.size} passed${if (retried > 0) " <span class=meta>($retried only after a retry)</span>" else ""}</h1><table><tr><th>Test</th>${if (devices) "<th>Device</th>" else ""}<th>Result</th><th>Time</th><th>Reason</th></tr>")
        runs.forEach { r ->
            val link = runDir.relativize(Path.of(r.dir)).resolve("report.html").toString()
            append("<tr><td><a href='${esc(link)}'>${esc(r.name)}</a>${if (r.attempt > 1) " <span class=meta>attempt ${r.attempt}</span>" else ""}<br><code>${esc(r.key)}</code></td>")
            if (devices) append("<td>${esc(r.device ?: "")}</td>")
            append("<td><span class='badge ${r.verdict}'>${r.verdict}</span>${minorBadge(r)}</td><td>${r.durationMillis / 1000}s</td>")
            append("<td>${esc(r.reasons.firstOrNull() ?: "")}</td></tr>")
        }
        append("</table></body></html>")
    }
}
