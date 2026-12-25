// Package game is what a bot can see and do.
package game

type Direction int

const (
	Left  Direction = -1
	Right Direction = 1
)

// SeeFriend reports whether a friend is in sight. It costs 5 gas more for
// anyone but a scout.
//
//gas:2
func SeeFriend() bool { panic("host") }

// Wave greets everyone in sight.
//
//gas:2
func Wave() { panic("host") }

// Turn turns the bot around.
//
//gas:2
func Turn(d Direction) { panic("host") }
