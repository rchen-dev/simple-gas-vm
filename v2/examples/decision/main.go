// Command decision runs a bot that turns until it sees a friend, and waves.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"

	"github.com/rchen-dev/simple-gas-vm/v2"
	"github.com/rchen-dev/simple-gas-vm/v2/examples/decision/game"
)

//go:embed game/game.go
var api string

const script = `package bot

import (
	"game"
	"gas"
)

func Decide() {
	for gas.Left() > 16 {
		if game.SeeFriend() {
			game.Wave()
			return
		}
		game.Turn(game.Left)
	}
}

func ShouldWave(distance int) bool {
	switch distance {
	case 0, 1:
		return game.SeeFriend()
	}
	return false
}
`

type entity struct {
	name  string
	scout bool
	turns int
	waves int
}

func (e *entity) SeeFriend(c *gasvm.Call) (bool, error) {
	if !e.scout {
		if err := c.Charge(5); err != nil {
			return false, err
		}
	}
	return e.turns > 0, nil
}

func (e *entity) Wave() { e.waves++ }

func (e *entity) Turn(d game.Direction) error {
	if d != game.Left {
		return fmt.Errorf("unknown direction %d", d)
	}
	e.turns++
	return nil
}

func main() {
	ctx := context.Background()
	env, err := gasvm.NewEnv[*entity](api, gasvm.Entry[func()]("Decide"), gasvm.Entry[func(int) bool]("ShouldWave"))
	if err != nil {
		log.Fatal(err)
	}
	program, err := env.Compile("bot.go", script)
	if err != nil {
		log.Fatal(err)
	}
	if program, err = env.Load(program.Save()); err != nil { // as a replay would
		log.Fatal(err)
	}
	for _, e := range []*entity{{name: "scout", scout: true}, {name: "regular"}} {
		bot, err := program.NewInstance(e, gasvm.Limits{Gas: 200, Memory: 1 << 10})
		if err != nil {
			log.Fatal(err)
		}
		result, err := bot.Run(ctx, "Decide")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s used %d gas and waved %d time(s)\n", e.name, result.GasUsed, e.waves)
		if result, err = bot.Run(ctx, "ShouldWave", 1); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s should wave: %t\n", e.name, result.Values[0])
	}
}
