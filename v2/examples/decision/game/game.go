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
//gas:15
func SeeFriend() bool { panic("host") }

// Wave greets everyone in sight.
//
//gas:15
func Wave() { panic("host") }

// Turn turns the bot around.
//
//gas:15
func Turn(d Direction) { panic("host") }
