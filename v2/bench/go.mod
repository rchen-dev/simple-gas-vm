module github.com/rchen-dev/simple-gas-vm/v2/bench

go 1.24

require (
	github.com/rchen-dev/simple-gas-vm v1.4.0
	github.com/rchen-dev/simple-gas-vm/v2 v2.0.0
)

require golang.org/x/tools v0.31.0 // indirect

replace github.com/rchen-dev/simple-gas-vm/v2 => ../
