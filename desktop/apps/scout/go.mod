// The engine is an internal package of Scout, and only a module below it may
// use that. Nothing of it is here: this module is for the desktop.
module github.com/adrianliechti/scout/app/capybara

go 1.27.5

require (
	github.com/adrianliechti/capybara/desktop v0.0.0
	github.com/adrianliechti/scout v0.3.7-0.20261231203546-32c2d1d9955e
	golang.org/x/crypto/x509roots/fallback v0.0.0-20261222204925-9fdfd382df7f
)

require (
	github.com/coder/websocket v1.8.16 // indirect
	golang.org/x/image v0.49.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/adrianliechti/capybara/desktop => ../..
