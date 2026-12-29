// Command symbols prints the characters of the terminal's font in order.
package main

import (
	"fmt"

	"github.com/adrianliechti/capybara/internal/terminal"
)

func main() { fmt.Print(terminal.AtlasCharacters()) }
