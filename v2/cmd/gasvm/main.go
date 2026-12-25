// Command gasvm helps the authors of scripts:
//
//	gasvm init game.go [folder]     set up a folder for scripts, with completion in editors
//	gasvm doc [game.go]             print the language page, or what a game offers
//	gasvm run [flags] bot.go [function [arguments]]
//	                                run a script without the game
//
// game.go is the API file of a game.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/rchen-dev/simple-gas-vm/v2"
)

const usage = `usage:
  gasvm init game.go [folder]     set up a folder for scripts, with completion in editors
  gasvm doc [game.go]             print the language page, or what a game offers
  gasvm run [flags] bot.go [function [arguments]]
                                  run a script without the game

game.go is the API file of a game. For the flags, see gasvm run -h.
`

func main() {
	err := command(os.Args[1:], os.Stdout)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var errUsage = errors.New("usage")

func command(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	switch name, args := args[0], args[1:]; {
	case name == "init" && len(args) == 1:
		return initialize(args[0], ".", out)
	case name == "init" && len(args) == 2:
		return initialize(args[0], args[1], out)
	case name == "doc" && len(args) == 0:
		_, err := io.WriteString(out, gasvm.Language)
		return err
	case name == "doc" && len(args) == 1:
		api, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		page, err := gasvm.Reference(string(api))
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, page)
		return err
	case name == "run":
		return run(args, out)
	}
	return errUsage
}

func initialize(apiPath, dir string, out io.Writer) error {
	api, err := os.ReadFile(apiPath)
	if err != nil {
		return err
	}
	files, err := gasvm.EditorFiles(string(api))
	if err != nil {
		return err
	}
	// Do not overwrite the module of someone's program.
	if old, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && !strings.HasPrefix(string(old), "// Written by gasvm") {
		return fmt.Errorf("%s already has a go.mod; choose another folder", dir)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(files[name]), 0o666); err != nil {
			return err
		}
	}
	scripts, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	if len(scripts) == 0 {
		path := filepath.Join(dir, "bot.go")
		if err := os.WriteFile(path, []byte("package bot\n\n// Decide runs each turn.\nfunc Decide() {\n}\n"), 0o666); err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %s\n", path)
	}
	fmt.Fprintf(out, "%s is ready for scripts; run init again when the game changes\n", dir)
	return nil
}

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("gasvm run", flag.ContinueOnError)
	apiPath := flags.String("api", "", "API `file` of the game (default: the one that gasvm init copied next to the script)")
	showGas := flags.Bool("gas", false, "show how much gas each line uses")
	showCalls := flags.Bool("calls", false, "show calls of the game's functions")
	times := flags.Int("n", 1, "how often to run the function")
	limit := flags.Int64("limit", 1_000_000, "gas for each run")
	memory := flags.Int64("memory", 16<<20, "bytes for each run")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return errUsage
	}
	path := flags.Arg(0)
	source, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	api, err := findAPI(*apiPath, path)
	if err != nil {
		return err
	}
	env, err := gasvm.NewFake(api, func(call string) {
		if *showCalls {
			fmt.Fprintln(out, "call:", call)
		}
	})
	if err != nil {
		return err
	}
	program, err := env.Compile(filepath.Base(path), string(source))
	if err != nil {
		return err
	}
	in, err := program.NewInstance(nil, gasvm.Limits{Gas: *limit, Memory: *memory})
	if err != nil {
		return err
	}
	in.Log = func(text string) { fmt.Fprintln(out, "log:", text) }
	if *showGas {
		in.Lines = map[int]int64{}
	}
	function, values := "Decide", []any(nil)
	if flags.NArg() > 1 {
		function = flags.Arg(1)
		for _, a := range flags.Args()[2:] {
			values = append(values, value(a))
		}
	}
	for range *times {
		res, runErr := in.Run(context.Background(), function, values...)
		for _, v := range res.Values {
			fmt.Fprintln(out, "result:", v)
		}
		if res.GasUsed > 0 || runErr == nil {
			fmt.Fprintf(out, "used %d gas and %d bytes, and keeps %d bytes\n", res.GasUsed, res.MemoryUsed, in.State())
		}
		if err = runErr; err != nil {
			break
		}
	}
	if *showGas {
		for i, line := range strings.Split(strings.TrimRight(string(source), "\r\n"), "\n") {
			gas := ""
			if n := in.Lines[i+1]; n > 0 {
				gas = strconv.FormatInt(n, 10)
			}
			fmt.Fprintf(out, "%10s | %s\n", gas, strings.TrimRight(line, "\r"))
		}
	}
	return err
}

// findAPI reads the API file. A script that needs no game can do without.
func findAPI(path, script string) (string, error) {
	if path == "" {
		copies, err := filepath.Glob(filepath.Join(filepath.Dir(script), ".gasvm", "*", "*.go"))
		if err != nil {
			return "", err
		}
		for _, c := range copies {
			if name := filepath.Base(filepath.Dir(c)); name != "gas" && name != "nn" {
				path = c
			}
		}
	}
	if path == "" {
		return "package game", nil
	}
	api, err := os.ReadFile(path)
	return string(api), err
}

// value turns an argument into a value: an int, a float64, a bool or a string.
func value(s string) any {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	if s == "true" || s == "false" {
		return s == "true"
	}
	return s
}
