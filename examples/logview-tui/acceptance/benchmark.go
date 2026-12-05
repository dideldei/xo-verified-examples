package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const benchPeriod = 20 * time.Millisecond
const latencyLimit = 2 * time.Second
const loadBatches = 300
const enduranceBatches = 600

type sample struct {
	Implementation string  `json:"implementation"`
	Profile        string  `json:"profile"`
	Round          int     `json:"round"`
	Metric         string  `json:"metric"`
	Unit           string  `json:"unit"`
	Value          float64 `json:"value"`
	Failure        string  `json:"failure,omitempty"`
	Requested      int     `json:"requested,omitempty"`
	StartNS        int64   `json:"start_ns,omitempty"`
	VisibleNS      int64   `json:"visible_ns,omitempty"`
}

func benchmarkEvent(prefix string, i int) string {
	group := "odd"
	if i%2 == 0 {
		group = "even"
	}
	return event("INFO", "bench", fmt.Sprintf("%s%06d %s", prefix, i, group))
}

func prepare(out string) {
	must(os.MkdirAll(out, 0755))
	for _, count := range []int{10000, 100000} {
		path := filepath.Join(out, fmt.Sprintf("startup-%d.ndjson", count))
		f, err := os.Create(path)
		must(err)
		for i := 1; i <= count; i++ {
			_, err = f.WriteString(benchmarkEvent("S", i))
			must(err)
		}
		must(f.Close())
	}
	for _, rate := range []int{100, 2000} {
		f, err := os.Create(filepath.Join(out, fmt.Sprintf("append-%d.ndjson", rate)))
		must(err)
		for i := 1; i <= enduranceBatches*rate/50; i++ {
			_, err = f.WriteString(benchmarkEvent("B", i))
			must(err)
		}
		must(f.Close())
	}
	manifest := map[string]any{
		"terminal": "120x40", "period_ms": 20, "rates_lines_per_s": []int{100, 2000},
		"load_batches": loadBatches, "endurance_batches": enduranceBatches, "latency_timeout_ms": 2000,
		"append_marker": "last event of batches 5, 10, 15, and so on", "input_plan": "End, filter even via Enter, open detail via Enter. Repeat 3 times per run, reset outside the measured interval.",
		"profiles": "start 10000 and 100000; idle keys; append+keys 100 and 2000; endurance at 2000",
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	must(err)
	must(os.WriteFile(filepath.Join(out, "plan.json"), data, 0600))
}
func cloneFile(src, dst string) {
	r, err := os.Open(src)
	must(err)
	defer r.Close()
	w, err := os.Create(dst)
	must(err)
	defer w.Close()
	_, err = io.Copy(w, r)
	must(err)
}

type feedObservation struct {
	mu      sync.Mutex
	maxSeen int
	first   map[int]time.Time
}

var recordMarker = regexp.MustCompile(`B[0-9]{6}`)

func (o *feedObservation) observe(view string, at time.Time) {
	seen := recordMarker.FindAllString(view, -1)
	if len(seen) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, match := range seen {
		index, _ := strconv.Atoi(match[1:])
		o.maxSeen = max(o.maxSeen, index)
		if previous, exists := o.first[index]; exists && previous.IsZero() {
			o.first[index] = at
		}
	}
}

type completedWrite struct {
	id      int
	at      time.Time
	backlog int
}
type writerResult struct {
	marks            []completedWrite
	count            int
	duration         time.Duration
	started, stopped time.Time
	err              error
}

func appendPlan(path string, lines []string, batchSize, batches int, o *feedObservation) <-chan writerResult {
	done := make(chan writerResult, 1)
	go func() {
		var r writerResult
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			r.err = err
			done <- r
			return
		}
		defer f.Close()
		started := time.Now()
		r.started = started
		for batch := 1; batch <= batches; batch++ {
			due := started.Add(time.Duration(batch) * benchPeriod)
			if wait := time.Until(due); wait > 0 {
				time.Sleep(wait)
			}
			first, last := (batch-1)*batchSize, batch*batchSize
			_, r.err = f.WriteString(strings.Join(lines[first:last], ""))
			at := time.Now()
			if r.err != nil {
				break
			}
			r.count = last
			if batch%5 == 0 {
				o.mu.Lock()
				r.marks = append(r.marks, completedWrite{last, at, max(0, last-o.maxSeen)})
				o.mu.Unlock()
			}
		}
		r.stopped = time.Now()
		r.duration = r.stopped.Sub(started)
		done <- r
	}()
	return done
}

type memoryCounters struct {
	cb, faults                                                                                      uint32
	peakWorking, working, peakPaged, paged, peakNonPaged, nonPaged, pagefile, peakPagefile, private uintptr
}

var memoryAPI = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

func processStats(proc windows.Handle) (cpuMS, workingMiB, privateMiB float64) {
	var creation, exit, kernel, user windows.Filetime
	must(windows.GetProcessTimes(proc, &creation, &exit, &kernel, &user))
	counter := func(v windows.Filetime) uint64 { return uint64(v.HighDateTime)<<32 | uint64(v.LowDateTime) }
	cpuMS = float64(counter(kernel)+counter(user)) / 10000
	m := memoryCounters{cb: uint32(unsafe.Sizeof(memoryCounters{}))}
	ok, _, err := memoryAPI.Call(uintptr(proc), uintptr(unsafe.Pointer(&m)), uintptr(m.cb))
	if ok == 0 {
		panic(err)
	}
	return cpuMS, float64(m.working) / (1 << 20), float64(m.private) / (1 << 20)
}
func collectKey(t *terminal, outputs *[]sample, base sample, keys, metric string, predicate func(string) bool) {
	req := base
	req.Metric, req.Unit = metric, "ms"
	start := time.Now()
	req.StartNS = start.UnixNano()
	must(t.send(keys))
	seen, err := t.wait(latencyLimit, predicate)
	if err != nil {
		req.Failure = "timeout"
	} else {
		req.Value = ms(seen.Sub(start))
		req.VisibleNS = seen.UnixNano()
	}
	*outputs = append(*outputs, req)
}
func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
func keysProfile(t *terminal, outputs *[]sample, base sample) {
	for i := 0; i < 3; i++ {
		must(t.send(up))
		if _, err := t.wait(latencyLimit, func(v string) bool { return strings.Contains(v, "Follow: OFF") }); err != nil {
			*outputs = append(*outputs, sample{Implementation: base.Implementation, Profile: base.Profile, Round: base.Round, Metric: "end", Unit: "ms", Failure: "setup did not pause"})
		} else {
			collectKey(t, outputs, base, end, "end", func(v string) bool { return strings.Contains(v, "Follow: ON") })
		}
		must(t.send("/even"))
		if _, err := t.wait(latencyLimit, func(v string) bool { return strings.Contains(v, "even") && filterPrompt(v, "even") }); err != nil {
			*outputs = append(*outputs, sample{Implementation: base.Implementation, Profile: base.Profile, Round: base.Round, Metric: "filter", Unit: "ms", Failure: "filter input setup"})
			must(t.send(esc))
		} else {
			collectKey(t, outputs, base, enter, "filter", func(v string) bool {
				return strings.Contains(v, "Hits: 5000") && !filterPrompt(v, "even")
			})
		}
		collectKey(t, outputs, base, enter, "detail", func(v string) bool { return strings.Contains(v, "Detail") })
		must(t.send(esc))
		t.wait(latencyLimit, func(v string) bool { return strings.Contains(v, "Follow: ON") && !strings.Contains(v, "Detail") })
		must(t.send("/" + enter))
		t.wait(latencyLimit, func(v string) bool { return strings.Contains(v, "Hits: 10000") })
	}
}
func filterPrompt(v, value string) bool {
	for _, row := range strings.Split(v, "\n") {
		if strings.Contains(row, "/") && strings.Contains(row, value) {
			return true
		}
	}
	return false
}

func benchRun(impl, exe, profile, fixtures, out string, round, initial, rate, batches int) (samples []sample) {
	base := sample{Implementation: impl, Profile: profile, Round: round}
	add := func(metric, unit string, val float64, failure string) {
		s := base
		s.Metric, s.Unit, s.Value, s.Failure = metric, unit, val, failure
		samples = append(samples, s)
	}
	defer func() {
		if p := recover(); p != nil {
			add("run", "", 0, fmt.Sprint(p))
		}
	}()
	dir := filepath.Join(out, fmt.Sprintf("%02d-%s-%s", round, impl, profile))
	must(os.MkdirAll(dir, 0755))
	path := filepath.Join(dir, "input.ndjson")
	cloneFile(filepath.Join(fixtures, fmt.Sprintf("startup-%d.ndjson", initial)), path)
	defer func() { _ = os.Remove(path) }()
	var lines []string
	observed := &feedObservation{first: make(map[int]time.Time)}
	if rate > 0 {
		data, err := os.ReadFile(filepath.Join(fixtures, fmt.Sprintf("append-%d.ndjson", rate)))
		must(err)
		lines = strings.Split(string(data), "\n")
		for i := range lines {
			lines[i] += "\n"
		}
		for batch := 5; batch <= batches; batch += 5 {
			observed.first[batch*rate/50] = time.Time{}
		}
	}
	self, err := os.Executable()
	must(err)
	pidFile := filepath.Join(dir, "app-start.txt")
	if err := os.Remove(pidFile); err != nil && !os.IsNotExist(err) {
		must(err)
	}
	t, err := openTerminal([]string{self, "wrap", exe, "--file", path, pidFile}, 120, 40, filepath.Join(dir, "terminal.vt"))
	must(err)
	defer t.close()
	seen, viewErr := t.wait(6*time.Second, func(v string) bool { return status(v, true, 10000, 0) && selected(v, fmt.Sprintf("S%06d", initial)) })
	var pid uint32
	var start int64
	data, err := os.ReadFile(pidFile)
	must(err)
	_, err = fmt.Sscan(string(data), &pid, &start)
	must(err)
	if viewErr != nil {
		add("first-view", "ms", 0, "timeout")
		return
	}
	if strings.HasPrefix(profile, "startup") {
		add("first-view", "ms", ms(seen.Sub(time.Unix(0, start))), "")
		must(t.send("q"))
		must(t.exit())
		return
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, pid)
	must(err)
	defer windows.CloseHandle(proc)
	if rate == 0 {
		keysProfile(t, &samples, base)
		must(t.send("q"))
		must(t.exit())
		return
	}
	t.mu.Lock()
	t.observe = observed.observe
	t.mu.Unlock()
	cpuStart, _, _ := processStats(proc)
	vtStart := t.bytesSeen.Load()
	writes := appendPlan(path, lines, rate/50, batches, observed)
	var keySamples []sample
	keysDone := make(chan struct{})
	if strings.HasPrefix(profile, "keys-load") {
		go func() {
			defer close(keysDone)
			defer func() {
				if p := recover(); p != nil {
					s := base
					s.Metric, s.Failure = "keys", fmt.Sprint(p)
					keySamples = append(keySamples, s)
				}
			}()
			time.Sleep(250 * time.Millisecond)
			keysProfile(t, &keySamples, base)
		}()
	} else {
		close(keysDone)
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var result writerResult
Sampling:
	for {
		select {
		case result = <-writes:
			break Sampling
		case <-ticker.C:
			if profile == "endurance" {
				_, working, private := processStats(proc)
				add("working-set", "MiB", working, "")
				add("private-commit", "MiB", private, "")
			}
		}
	}
	if profile == "endurance" {
		cpuEnd, working, private := processStats(proc)
		add("cpu", "ms", cpuEnd-cpuStart, "")
		add("working-set", "MiB", working, "")
		add("private-commit", "MiB", private, "")
	}
	add("active-vt-bytes", "bytes", float64(t.bytesSeen.Load()-vtStart), "")
	<-keysDone
	for _, keySample := range keySamples {
		if keySample.Failure == "" && (keySample.StartNS < result.started.UnixNano() || keySample.VisibleNS > result.stopped.UnixNano()) {
			keySample.Failure = "response outside active append interval"
		}
		samples = append(samples, keySample)
	}
	must(result.err)
	add("append-count", "lines", float64(result.count), "")
	add("actual-rate", "lines/s", float64(result.count)/result.duration.Seconds(), "")
	add("append-duration", "ms", ms(result.duration), "")
	finalMarker := fmt.Sprintf("B%06d", result.count)
	if _, err := t.wait(latencyLimit, func(v string) bool { return status(v, true, 10000, 0) && selected(v, finalMarker) }); err != nil {
		add("final-window", "", 0, "final count/selection timeout")
	} else {
		must(t.send("/B000001" + enter))
		expected := 1
		if result.count >= 10001 {
			expected = 0
		}
		_, err := t.wait(latencyLimit, func(v string) bool { return status(v, true, expected, 0) })
		if err != nil {
			add("final-window", "", 0, "retention timeout")
		} else {
			if profile == "endurance" {
				oldest := fmt.Sprintf("B%06d", result.count-9999)
				must(t.send("/" + oldest + enter))
				_, err = t.wait(latencyLimit, func(v string) bool { return status(v, true, 1, 0) && selected(v, oldest) })
			}
			if err != nil {
				add("final-window", "", 0, "oldest retained record timeout")
			} else {
				add("final-window", "", 1, "")
			}
		}
		must(t.send("/" + enter))
	}
	observed.mu.Lock()
	for _, m := range result.marks {
		if !strings.HasPrefix(profile, "append") {
			break
		}
		at := observed.first[m.id]
		s := base
		s.Metric, s.Unit, s.Requested = "append-visibility", "ms", m.id
		s.StartNS = m.at.UnixNano()
		if !at.IsZero() {
			s.VisibleNS = at.UnixNano()
		}
		switch {
		case at.IsZero() || at.Sub(m.at) > latencyLimit:
			s.Failure = "timeout"
		default:
			s.Value = max(0, ms(at.Sub(m.at)))
		}
		samples = append(samples, s)
		s.Metric, s.Unit, s.Value, s.Failure = "visible-backlog", "lines", float64(m.backlog), ""
		samples = append(samples, s)
	}
	observed.mu.Unlock()
	must(t.send("q"))
	must(t.exit())
	return samples
}

func benchmark(goExe, xoExe, fixtures, out string, rounds int) {
	must(os.MkdirAll(out, 0755))
	f, err := os.Create(filepath.Join(out, "samples.ndjson"))
	must(err)
	defer f.Close()
	enc := json.NewEncoder(f)
	apps := []struct{ name, exe string }{{"go", goExe}, {"xo", xoExe}}
	profiles := []struct {
		name                   string
		initial, rate, batches int
	}{
		{"startup-10000", 10000, 0, 0}, {"startup-100000", 100000, 0, 0}, {"keys-idle", 10000, 0, 0},
		{"append-100", 10000, 100, loadBatches}, {"append-2000", 10000, 2000, loadBatches},
		{"keys-load-100", 10000, 100, loadBatches}, {"keys-load-2000", 10000, 2000, loadBatches}, {"endurance", 10000, 2000, enduranceBatches},
	}
	for round := 0; round <= rounds; round++ {
		for _, p := range profiles {
			for offset := range apps {
				app := apps[(offset+round)%len(apps)]
				findings := benchRun(app.name, app.exe, p.name, fixtures, out, round, p.initial, p.rate, p.batches)
				failures := 0
				for _, s := range findings {
					must(enc.Encode(s))
					if s.Failure != "" {
						failures++
					}
				}
				fmt.Printf("round %d %s %s: %d samples, %d failures\n", round, app.name, p.name, len(findings), failures)
			}
		}
	}
}
