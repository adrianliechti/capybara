module github.com/adrianliechti/capybara/desktop/apps/terminal

go 1.27.5

require (
	github.com/adrianliechti/capybara/desktop v0.0.0
	github.com/adrianliechti/terminal v0.0.4
	github.com/coder/websocket v1.8.17
)

require (
	github.com/adrianliechti/go-cli v0.2.1 // indirect
	github.com/adrianliechti/scout v0.3.5 // indirect
	golang.org/x/image v0.49.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/adrianliechti/capybara/desktop => ../..
