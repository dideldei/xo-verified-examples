package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type terminal struct {
	console, process          windows.Handle
	input, output, transcript *os.File
	mu                        sync.Mutex
	screen                    *screen
	changed                   chan struct{}
	done                      chan struct{}
	started                   time.Time
	observe                   func(string, time.Time)
	bytesSeen                 atomic.Int64
}

func openTerminal(args []string, cols, rows int, transcript string) (*terminal, error) {
	t := &terminal{screen: newScreen(cols, rows), changed: make(chan struct{}, 1), done: make(chan struct{})}
	var input, output windows.Handle
	var err error
	if err = windows.CreatePipe(&input, &t.console, nil, 0); err != nil {
		return nil, err
	}
	t.input = os.NewFile(uintptr(t.console), "conpty-input")
	t.console = 0
	defer func() {
		if input != 0 {
			windows.CloseHandle(input)
		}
	}()
	var reader windows.Handle
	if err = windows.CreatePipe(&reader, &output, nil, 0); err != nil {
		t.input.Close()
		return nil, err
	}
	defer func() {
		if output != 0 {
			windows.CloseHandle(output)
		}
	}()
	t.output = os.NewFile(uintptr(reader), "conpty-output")
	defer func() {
		if err != nil {
			t.close()
		}
	}()
	if err = os.MkdirAll(filepath.Dir(transcript), 0755); err != nil {
		return nil, err
	}
	t.transcript, err = os.Create(transcript)
	if err != nil {
		return nil, err
	}
	if err = windows.CreatePseudoConsole(windows.Coord{X: int16(cols), Y: int16(rows)}, input, output, 0, &t.console); err != nil {
		return nil, fmt.Errorf("ConPTY: %w", err)
	}
	windows.CloseHandle(input)
	windows.CloseHandle(output)
	input, output = 0, 0
	go func() {
		defer close(t.done)
		buf := make([]byte, 32*1024)
		for {
			n, e := t.output.Read(buf)
			if n > 0 {
				t.bytesSeen.Add(int64(n))
				t.transcript.Write(buf[:n])
				t.mu.Lock()
				t.screen.feed(buf[:n])
				if t.observe != nil {
					t.observe(t.screen.view(), time.Now())
				}
				t.mu.Unlock()
				select {
				case t.changed <- struct{}{}:
				default:
				}
			}
			if e != nil {
				return
			}
		}
	}()
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer attributes.Delete()
	update := windows.NewLazySystemDLL("kernel32.dll").NewProc("UpdateProcThreadAttribute")
	ok, _, updateErr := update.Call(uintptr(unsafe.Pointer(attributes.List())), 0,
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, uintptr(t.console), unsafe.Sizeof(t.console), 0, 0)
	if ok == 0 {
		err = updateErr
		return nil, err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	app, err := windows.UTF16PtrFromString(args[0])
	if err != nil {
		return nil, err
	}
	cmd, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return nil, err
	}
	var proc windows.ProcessInformation
	t.started = time.Now()
	err = windows.CreateProcess(app, cmd, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, nil, nil, &startup.StartupInfo, &proc)
	if err != nil {
		return nil, fmt.Errorf("CreateProcess: %w", err)
	}
	windows.CloseHandle(proc.Thread)
	t.process = proc.Process
	return t, nil
}

func (t *terminal) close() {
	if t.process != 0 {
		if status, _ := windows.WaitForSingleObject(t.process, 0); status == uint32(windows.WAIT_TIMEOUT) {
			windows.TerminateProcess(t.process, 1)
		}
		windows.CloseHandle(t.process)
	}
	if t.input != nil {
		t.input.Close()
	}
	if t.console != 0 {
		windows.ClosePseudoConsole(t.console)
		<-t.done
	}
	if t.output != nil {
		t.output.Close()
	}
	if t.transcript != nil {
		t.transcript.Close()
	}
}

func (t *terminal) send(keys string) error {
	_, err := io.WriteString(t.input, keys)
	return err
}
func (t *terminal) resize(cols, rows int) error {
	t.mu.Lock()
	t.screen.resize(cols, rows)
	t.mu.Unlock()
	return windows.ResizePseudoConsole(t.console, windows.Coord{X: int16(cols), Y: int16(rows)})
}
func (t *terminal) view() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.screen.view()
}
func (t *terminal) wait(limit time.Duration, condition func(string) bool) (time.Time, error) {
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	for {
		if condition(t.view()) {
			return time.Now(), nil
		}
		select {
		case <-t.changed:
		case <-timeout.C:
			return time.Time{}, fmt.Errorf("timeout after %v; final screen:\n%s", limit, t.view())
		}
	}
}
func (t *terminal) exit() error {
	status, err := windows.WaitForSingleObject(t.process, 3000)
	if err != nil {
		return err
	}
	if status != 0 {
		return fmt.Errorf("process did not exit: wait=%d", status)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(t.process, &code); err != nil {
		return err
	}
	if code != 0 && code != 130 && code != 0xc000013a {
		return fmt.Errorf("exit code %#x", code)
	}
	return nil
}
