package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const api = `// Package game is a test.
package game

type Unit struct{ ID, HP int }

var units = []Unit{{1, 50}, {2, 30}}

// Enemies lists the enemies.
//
//gas:20
func Enemies() []Unit { return units }

//gas:5
func Attack(id int) bool
`

func TestCommand(t *testing.T) {
	dir := t.TempDir()
	apiPath, bots := filepath.Join(dir, "api.go"), filepath.Join(dir, "bots")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want string, args ...string) {
		t.Helper()
		var out strings.Builder
		if err := command(args, &out); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("%v: got %v and\n%s\nwant %s", args, err, out.String(), want)
		}
	}
	write(apiPath, api)
	run("is ready", "init", apiPath, bots)
	bot := filepath.Join(bots, "bot.go")
	run("used 1 gas", "run", bot)

	script := "package bot\n\nimport (\n\t\"game\"\n\t\"gas\"\n\t\"nn\"\n)\n\nvar runs = 0\n\nfunc Decide() int {\n\truns++\n\tgas.Log(\"hi\")\n\tgame.Attack(game.Enemies()[1].ID)\n\treturn runs\n}\n\n" +
		"func Add(a int, b float64, c bool, d string) float64 { nn.Dense(nil, nil, nil, nil); return float64(a+len(d)) + b }\n"
	write(bot, script)
	run("is ready", "init", apiPath, bots) // again, and the script stays
	if got, err := os.ReadFile(bot); err != nil || string(got) != script {
		t.Errorf("got %s, %v", got, err)
	}
	run("log: hi\ncall: Enemies() = [{1 50} {2 30}]\ncall: Attack(2) = false\nresult: 1\n", "run", "-calls", bot)
	run("result: 3\n", "run", "-n", "3", bot)
	run(" | \truns++\n         5 | \tgas.Log(\"hi\")\n", "run", "-gas", bot)
	run("result: 5.5\n", "run", "-api", apiPath, bot, "Add", "1", "1.5", "true", "abc")
	run("- `Enemies() []Unit` (20 gas)", "doc", apiPath)
	run("# Script language", "doc")

	for _, args := range [][]string{nil, {"what"}, {"init"}, {"run"}} {
		if err := command(args, &strings.Builder{}); !errors.Is(err, errUsage) {
			t.Errorf("%v: got %v", args, err)
		}
	}
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o777); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(other, "go.mod"), "module mine\n")
	if err := command([]string{"init", apiPath, other}, &strings.Builder{}); err == nil {
		t.Error("overwrote a go.mod")
	}
	if err := command([]string{"run", "-limit", "10", bot}, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "out of gas") {
		t.Errorf("got %v", err)
	}

	// Editors see what the go command sees.
	if testing.Short() {
		t.Skip("needs the Go toolchain")
	}
	cmd := exec.Command("go", "vet", ".")
	cmd.Dir = bots
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
