module github.com/TheSlopMachine/llm-router/scripts

go 1.27.1

require (
	github.com/TheSlopMachine/lifecycle v0.1.0
	github.com/bitfield/script v0.25.0
)

require (
	github.com/itchyny/gojq v0.12.13 // indirect
	github.com/itchyny/timefmt-go v0.1.5 // indirect
	mvdan.cc/sh/v3 v3.7.0 // indirect
)

replace github.com/TheSlopMachine/lifecycle => ../../lifecycle
