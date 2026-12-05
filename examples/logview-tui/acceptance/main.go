package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

func absolute(s string) string { v, err := filepath.Abs(s); must(err); return v }

func smoke(out string) {
	self, err := os.Executable()
	must(err)
	t, err := openTerminal([]string{self, "probe"}, 80, 24, out)
	must(err)
	defer t.close()
	x := &exercise{t: t}
	x.visible("ConPTY READY Ä 中文 😀")
	must(t.resize(120, 40))
	x.visible("size=120x40")
	must(t.send("q"))
	must(t.exit())
	fmt.Println("ConPTY, UTF-8 output, resize and input verified")
}

func probe() {
	input, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	must(err)
	output, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	must(err)
	os.Stdin, os.Stdout = input, output
	in, out := windows.Handle(input.Fd()), windows.Handle(output.Fd())
	var mode uint32
	must(windows.GetConsoleMode(in, &mode))
	must(windows.SetConsoleMode(in, mode&^7|0x200))
	must(windows.SetConsoleMode(out, 7))
	must(windows.SetConsoleOutputCP(65001))
	fmt.Print("\x1b[2J\x1b[HConPTY READY Ä 中文 😀")
	go func() {
		for {
			var info windows.ConsoleScreenBufferInfo
			if windows.GetConsoleScreenBufferInfo(out, &info) == nil && info.Size.X == 120 {
				fmt.Print("\x1b[2;1Hsize=120x40")
			}
			time.Sleep(40 * time.Millisecond)
		}
	}()
	buf := make([]byte, 16)
	_, err = os.Stdin.Read(buf)
	must(err)
	if !strings.Contains(string(buf), "q") {
		os.Exit(1)
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "accept EXE OUT | prepare OUT | bench GO_EXE XO_EXE FIXTURES OUT | smoke TRANSCRIPT")
		os.Exit(2)
	}
	switch args[0] {
	case "wrap":
		wrapper(args[1:])
	case "probe":
		probe()
	case "smoke":
		smoke(absolute(args[1]))
	case "prepare":
		prepare(absolute(args[1]))
	case "pilot":
		r := benchRun("go", absolute(args[1]), "keys-load-2000", absolute(args[2]), absolute(args[3]), 0, 10000, 2000, loadBatches)
		for _, s := range r {
			fmt.Printf("%+v\n", s)
		}
	case "bench":
		rounds := 4
		if len(args) > 5 {
			n, e := strconv.Atoi(args[5])
			must(e)
			rounds = n
		}
		benchmark(absolute(args[1]), absolute(args[2]), absolute(args[3]), absolute(args[4]), rounds)
	case "edges":
		if !contractEdges(absolute(args[1]), absolute(args[2])) {
			os.Exit(1)
		}
	case "accept":
		if !acceptance(absolute(args[1]), absolute(args[2])) {
			os.Exit(1)
		}
	default:
		os.Exit(2)
	}
}

func launch(exe, path string, cols, rows int, transcript string) (*terminal, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return openTerminal([]string{self, "wrap", exe, "--file", path}, cols, rows, transcript)
}
