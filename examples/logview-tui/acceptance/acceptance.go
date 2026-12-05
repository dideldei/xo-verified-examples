package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

const (
	up        = "\x1b[A"
	down      = "\x1b[B"
	pgup      = "\x1b[5~"
	pgdown    = "\x1b[6~"
	end       = "\x1b[F"
	enter     = "\r"
	esc       = "\x1b"
	interrupt = "\x03"
	stamp     = "2026-01-02T03:04:05Z"
)

type result struct {
	Case       string `json:"case"`
	Pass       bool   `json:"pass"`
	Error      string `json:"error,omitempty"`
	Transcript string `json:"transcript"`
}
type scenario struct {
	name, initial string
	run           func(*exercise)
}
type exercise struct {
	t    *terminal
	path string
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func write(path, data string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	must(err)
	defer file.Close()
	_, err = file.WriteString(data)
	must(err)
}
func event(level, service, message string) string {
	data, err := json.Marshal(struct {
		TS      string `json:"ts"`
		Level   string `json:"level"`
		Service string `json:"service"`
		Message string `json:"message"`
	}{stamp, level, service, message})
	must(err)
	return string(data) + "\n"
}
func sequence(prefix string, first, last int) string {
	var b strings.Builder
	for i := first; i <= last; i++ {
		fmt.Fprintf(&b, "%s", event("INFO", "stream", fmt.Sprintf("%s%06d", prefix, i)))
	}
	return b.String()
}
func status(view string, on bool, hits, dropped int) bool {
	follow := "OFF"
	if on {
		follow = "ON"
	}
	tokens := strings.Fields(strings.ReplaceAll(view, ",", ""))
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] == "Follow:" && tokens[i+1] == follow && strings.Contains(strings.Join(tokens[i+2:], " "), fmt.Sprintf("Hits: %d ", hits)) {
			for j := i + 2; j+1 < len(tokens); j++ {
				if tokens[j] == "Dropped:" && tokens[j+1] == fmt.Sprint(dropped) {
					return true
				}
			}
		}
	}
	return false
}
func selected(view, marker string) bool {
	for _, row := range strings.Split(view, "\n") {
		if strings.Contains(row, "> ") && strings.Contains(row, marker) {
			return true
		}
	}
	return false
}
func hasAll(view string, markers ...string) bool {
	for _, m := range markers {
		if !strings.Contains(view, m) {
			return false
		}
	}
	return true
}
func (x *exercise) expect(description string, condition func(string) bool) {
	_, err := x.t.wait(5*time.Second, condition)
	if err != nil {
		panic(fmt.Errorf("%s: %w", description, err))
	}
}
func (x *exercise) state(on bool, hits, dropped int, marker string) {
	x.expect(fmt.Sprintf("Follow=%t Hits=%d Dropped=%d Auswahl=%q", on, hits, dropped, marker), func(v string) bool {
		return status(v, on, hits, dropped) && (marker == "" || selected(v, marker))
	})
}
func (x *exercise) visible(markers ...string) {
	x.expect(fmt.Sprintf("sichtbar %q", markers), func(v string) bool { return hasAll(v, markers...) })
}
func (x *exercise) key(keys string) { must(x.t.send(keys)) }
func (x *exercise) add(data string) { write(x.path, data) }
func (x *exercise) filter(value string) {
	x.key("/")
	x.visible("/")
	// Sending the full query in one write also exercises ConPTY's UTF-8 input decoding.
	x.key(value + enter)
}
func (x *exercise) stable(description string, condition func(string) bool) {
	until := time.Now().Add(220 * time.Millisecond)
	for time.Now().Before(until) {
		if v := x.t.view(); !condition(v) {
			panic(fmt.Errorf("%s: unexpected screen:\n%s", description, v))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func (x *exercise) upload(data []string, period time.Duration) (func(), *atomic.Int64) {
	stop, done := make(chan struct{}), make(chan struct{})
	var count atomic.Int64
	go func() {
		defer close(done)
		file, err := os.OpenFile(x.path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return
		}
		defer file.Close()
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for _, record := range data {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			if _, err := file.WriteString(record); err != nil {
				return
			}
			count.Add(1)
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(stop); <-done }) }, &count
}
func testCases() []scenario {
	one := event("INFO", "api", "initial")
	sized := event("INFO", "api", "limit-ok")
	sized = strings.TrimSuffix(sized, "\n")
	sized = strings.Replace(sized, "limit-ok", "limit-ok"+strings.Repeat("x", 65536-len(sized)), 1)
	return []scenario{
		{"01-append", one, func(x *exercise) {
			x.state(true, 1, 0, "initial")
			x.add(strings.TrimSuffix(event("WARN", "live", "joined"), "\n")[:30])
			x.stable("unvollständiges Fragment", func(v string) bool { return !strings.Contains(v, "joined") && !status(v, true, 2, 0) })
			x.add(strings.TrimSuffix(event("WARN", "live", "joined"), "\n")[30:] + "\r")
			x.stable("vollständiges JSON ohne LF", func(v string) bool { return !strings.Contains(v, "joined") && !status(v, true, 2, 0) })
			x.add("\n" + event("ERROR", "live", "after-crlf"))
			x.state(true, 3, 0, "after-crlf")
			x.expect("joined erscheint genau einmal", func(v string) bool { return strings.Count(v, "joined") == 1 })
		}},
		{"02-invalid", one, func(x *exercise) {
			x.state(true, 1, 0, "initial")
			x.add("\n\r\n{bad}\n" + event("INFO", "api", "bad\xffutf")[:0] + strings.Replace(event("INFO", "api", "BADBYTE"), "BADBYTE", "\xff", 1))
			x.add(strings.Replace(event("INFO", "api", "bad-date"), stamp, "2026-01-02", 1))
			x.add(event("TRACE", "api", "bad-level") + event("INFO", "", "empty-service"))
			x.add(sized + "\n" + sized + "x" + "\n" + sized + "\r\n" + strings.Repeat("z", 512*1024))
			x.add("\n" + event("ERROR", "api", "recovered"))
			x.state(true, 4, 7, "recovered")
			x.visible("limit-ok")
		}},
		{"03-navigation", sequence("nav", 1, 65), func(x *exercise) {
			x.state(true, 65, 0, "nav000065")
			x.key(up)
			x.state(false, 65, 0, "nav000064")
			x.key(down)
			x.state(false, 65, 0, "nav000065")
			x.key(pgup)
			x.expect("PageUp wählt einen früheren sichtbaren Treffer", func(v string) bool {
				return status(v, false, 65, 0) && strings.Contains(v, "> ") && !selected(v, "nav000065")
			})
			x.key(pgdown)
			x.state(false, 65, 0, "nav000065")
			x.key(up)
			x.state(false, 65, 0, "nav000064")
			x.key(enter)
			x.visible("Detail", "nav000064")
			x.add(event("INFO", "stream", "nav000066"))
			x.expect("Detail bleibt während Append geöffnet", func(v string) bool { return hasAll(v, "Detail", "nav000064") })
			x.key(esc)
			x.state(false, 66, 0, "nav000064")
			x.key(end)
			x.state(true, 66, 0, "nav000066")
		}},
		{"04-filter", event("DEBUG", "München", "lower-debug") + event("INFO", "api", "München 中文 😀 exact") + event("WARN", "api", "münchen lower") + event("ERROR", "api", "München exact-error"), func(x *exercise) {
			x.state(true, 4, 0, "exact-error")
			x.visible("中文", "😀")
			x.filter("München")
			x.state(true, 3, 0, "exact-error")
			x.key("3")
			x.state(true, 1, 0, "exact-error")
			x.key("/discard" + esc)
			x.state(true, 1, 0, "exact-error")
			x.filter("不存在😀")
			x.state(true, 0, 0, "")
			x.filter("")
			x.state(true, 2, 0, "exact-error")
			x.key("4")
			x.state(true, 1, 0, "exact-error")
			x.key("2")
			x.state(true, 3, 0, "exact-error")
			x.key("1")
			x.state(true, 4, 0, "exact-error")
			x.key(up)
			x.state(false, 4, 0, "lower")
			x.filter("München")
			x.state(false, 3, 0, "exact-error")
			x.key(up)
			x.state(false, 3, 0, "exact")
			x.filter("中文 😀")
			x.state(false, 1, 0, "exact")
		}},
		{"05-retention", sequence("keep", 1, 10001), func(x *exercise) {
			x.state(true, 10000, 0, "keep010001")
			x.filter("keep000001")
			x.state(true, 0, 0, "")
			x.filter("")
			x.state(true, 10000, 0, "keep010001")
			x.key(up)
			x.state(false, 10000, 0, "keep010000")
			x.add(sequence("keep", 10002, 20001))
			x.state(false, 10000, 0, "keep010002")
			x.key(end)
			x.state(true, 10000, 0, "keep020001")
		}},
		{"06-resize", event("INFO", "api", "resize target Ä 中文 😀 "+strings.Repeat("word ", 14)+"WIDE_TAIL") + event("INFO", "api", "resize newest"), func(x *exercise) {
			x.state(true, 2, 0, "resize newest")
			x.filter("resize")
			x.state(true, 2, 0, "resize newest")
			x.key(up)
			x.state(false, 2, 0, "resize target")
			x.key(enter)
			x.visible("Detail", "Ä 中文 😀")
			data := make([]string, 200)
			for i := range data {
				data[i] = event("INFO", "api", fmt.Sprintf("upload%04d", i+1))
			}
			stop, count := x.upload(data, 10*time.Millisecond)
			defer stop()
			time.Sleep(80 * time.Millisecond)
			before := count.Load()
			must(x.t.resize(120, 40))
			x.expect("Detailtext auf 120 Spalten neu umgebrochen", func(v string) bool {
				return strings.Contains(v, "Detail") && sameRow(v, "Ä 中文 😀", "WIDE_TAIL")
			})
			time.Sleep(190 * time.Millisecond)
			if count.Load() <= before {
				panic("kein Append während Resize")
			}
			must(x.t.resize(80, 24))
			x.expect("Detailtext wieder auf 80 Spalten umgebrochen", func(v string) bool {
				return hasAll(v, "Detail", "Ä 中文 😀", "WIDE_TAIL") && !sameRow(v, "Ä 中文 😀", "WIDE_TAIL")
			})
			x.key(esc)
			x.state(false, 2, 0, "resize target")
			stop()
			total := int(count.Load())
			x.filter("")
			x.state(false, 2+total, 0, "resize target")
			x.key(end)
			x.state(true, 2+total, 0, fmt.Sprintf("upload%04d", total))
		}},
		{"07-control", one, func(x *exercise) {
			x.state(true, 1, 0, "initial")
			x.add(event("WARN", "api", "injected \x1b[H\x1b[2J\x1b]0;REPLACED\x07 trailing"))
			x.state(true, 2, 0, "injected")
			x.visible("initial", "trailing")
			x.key(enter)
			x.visible("Detail", "injected", "trailing")
			x.key(esc)
			x.state(true, 2, 0, "injected")
			x.t.mu.Lock()
			changed := x.t.screen.title == "REPLACED"
			x.t.mu.Unlock()
			if changed {
				panic("Logdaten haben den Terminaltitel geändert")
			}
		}},
	}
}

func check(test scenario, exe, out string) (r result) {
	r = result{Case: test.name, Transcript: filepath.Join(out, test.name+".vt")}
	defer func() {
		if e := recover(); e != nil {
			r.Error = fmt.Sprint(e)
		}
	}()
	path := filepath.Join(out, test.name+".ndjson")
	must(os.WriteFile(path, []byte(test.initial), 0600))
	t, err := launch(exe, path, 80, 24, r.Transcript)
	must(err)
	defer t.close()
	x := &exercise{t, path}
	test.run(x)
	must(t.send("q"))
	must(t.exit())
	r.Pass = true
	return r
}

func consoleMode() string {
	var in, out uint32
	a := windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &in)
	b := windows.GetConsoleMode(windows.Handle(os.Stdout.Fd()), &out)
	if a != nil || b != nil {
		return fmt.Sprintf("ERROR %v %v", a, b)
	}
	cp, cperr := windows.GetConsoleCP()
	outputCP, outputErr := windows.GetConsoleOutputCP()
	if cperr != nil || outputErr != nil {
		return "ERROR reading codepages"
	}
	return fmt.Sprintf("%08x/%08x/%d/%d", in, out, cp, outputCP)
}
func wrapper(argv []string) {
	// Keep a parent attached to the same pseudoconsole through child exit.
	// Suppress the parent's default Ctrl+C termination without making the child inherit the ignore flag.
	handler := windows.NewCallback(func(kind uint32) uintptr {
		if kind == 0 {
			return 1
		}
		return 0
	})
	ok, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler").Call(handler, 1)
	if ok == 0 {
		panic(err)
	}
	input, openErr := os.OpenFile("CONIN$", os.O_RDWR, 0)
	must(openErr)
	output, openErr := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	must(openErr)
	os.Stdin, os.Stdout, os.Stderr = input, output, output
	before := consoleMode()
	cmd := exec.Command(argv[0], argv[1:3]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	code := 0
	appStart := time.Now().UnixNano()
	must(cmd.Start())
	if len(argv) > 3 {
		must(os.WriteFile(argv[3], []byte(fmt.Sprintf("%d %d", cmd.Process.Pid, appStart)), 0600))
	}
	if err := cmd.Wait(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			panic(err)
		}
	}
	after := consoleMode()
	fmt.Printf("\r\nBEFORE %s\r\nAFTER  %s\r\nPARENT-RETURN ok=%t code=%#x\r\n", before, after, before == after && !strings.HasPrefix(before, "ERROR"), uint32(code))

}
func shutdownCase(name, key, exe, out string, active bool) (r result) {
	r = result{Case: name, Transcript: filepath.Join(out, name+".vt")}
	defer func() {
		if e := recover(); e != nil {
			r.Error = fmt.Sprint(e)
		}
	}()
	path := filepath.Join(out, name+".ndjson")
	must(os.WriteFile(path, []byte(event("INFO", "api", "before-quit")), 0600))
	self, err := os.Executable()
	must(err)
	t, err := openTerminal([]string{self, "wrap", exe, "--file", path}, 80, 24, r.Transcript)
	must(err)
	defer t.close()
	x := &exercise{t, path}
	x.state(true, 1, 0, "before-quit")
	count := &atomic.Int64{}
	stop := func() {}
	if active {
		data := make([]string, 1000)
		for i := range data {
			data[i] = event("INFO", "api", fmt.Sprintf("quit%06d", i+1))
		}
		stop, count = x.upload(data, 4*time.Millisecond)
		x.visible("quit000001")
	}
	func() {
		defer stop()
		x.key(key)
		x.expect("Rückgabe an Elternprozess, Konsolenmodi und Codepages wie vor Start", func(v string) bool {
			if strings.Contains(v, "PARENT-RETURN ok=false") {
				panic(fmt.Errorf("terminal modes changed:\n%s", v))
			}
			t.mu.Lock()
			restored := !t.screen.alt && t.screen.cursor
			t.mu.Unlock()
			return restored && strings.Contains(v, "PARENT-RETURN ok=true") && hasAll(v, "code=") && (strings.Contains(v, "code=0x0") || strings.Contains(v, "code=0x82") || strings.Contains(v, "code=0xc000013a"))
		})
	}()
	restarted, err := launch(exe, path, 80, 24, filepath.Join(out, name+"-restart.vt"))
	must(err)
	defer restarted.close()
	y := &exercise{restarted, path}
	total := int(count.Load())
	last := "before-quit"
	if total > 0 {
		last = fmt.Sprintf("quit%06d", total)
	}
	y.state(true, 1+total, 0, last)
	must(restarted.send("q"))
	must(restarted.exit())
	r.Pass = true
	return r
}
func acceptance(exe, out string) bool {
	must(os.MkdirAll(out, 0755))
	var results []result
	for _, test := range testCases() {
		r := check(test, exe, out)
		results = append(results, r)
		fmt.Printf("%s pass=%t\n", r.Case, r.Pass)
	}
	for _, item := range []struct {
		name, key string
		active    bool
	}{
		{"08-q-idle", "q", false}, {"08-ctrlc-idle", interrupt, false}, {"08-q-append", "q", true}, {"08-ctrlc-append", interrupt, true},
	} {
		r := shutdownCase(item.name, item.key, exe, out, item.active)
		results = append(results, r)
		fmt.Printf("%s pass=%t\n", r.Case, r.Pass)
	}
	data, err := json.MarshalIndent(results, "", "  ")
	must(err)
	must(os.WriteFile(filepath.Join(out, "results.json"), data, 0600))
	for _, r := range results {
		if !r.Pass {
			return false
		}
	}
	return true
}

func contractEdges(exe, out string) bool {
	must(os.MkdirAll(out, 0755))
	data := strings.Replace(event("INFO", "api", "bad-leap"), stamp, "2026-01-02T03:04:60Z", 1)
	data += strings.Replace(event("INFO", "api", "bad-message"), "\"bad-message\"", "null", 1)
	data += "[]\n"
	data += strings.Replace(event("INFO", "api", "with-extra"), "}\n", ",\"ignored\":{\"list\":[1,true]}}\n", 1)
	r := check(scenario{"rfc3339-fields", data, func(x *exercise) { x.state(true, 1, 3, "with-extra") }}, exe, out)
	raw, err := json.MarshalIndent(r, "", "  ")
	must(err)
	must(os.WriteFile(filepath.Join(out, "results.json"), raw, 0600))
	fmt.Printf("%s pass=%t\n", r.Case, r.Pass)
	return r.Pass
}

func sameRow(view string, markers ...string) bool {
	for _, row := range strings.Split(view, "\n") {
		if hasAll(row, markers...) {
			return true
		}
	}
	return false
}
