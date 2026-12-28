//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/facts"
	"github.com/adrianliechti/capybara/internal/health"
)

func machineName() string {
	switch board {
	case pi4:
		return "Raspberry Pi 4"
	case pi5:
		return "Raspberry Pi 5"
	}
	if onPC() {
		return "ARM server"
	}
	return "QEMU virt"
}

// describeHealth is the command temp for the management service.
func describeHealth(w *facts.Writer) {
	if !onPi() {
		return
	}
	w.Open("health", '{')
	milli, good := temperature()
	w.Flag("measured", good)
	w.Number("milli", uint64(max(milli, 0)))
	w.Flag("slow", watch.Slow)
	w.Flag("watched", watched)
	if fan.base != 0 {
		w.Open("fan", '{')
		w.Flag("found", fan.found)
		w.Number("percent", uint64(fan.speed*100/health.FullSpeed))
		w.Number("rpm", uint64(fanRPM()))
		w.Close('}')
	}
	w.Open("warnings", '[')
	for i := range health.Warnings {
		if watch.Seen>>i&1 == 0 {
			continue
		}
		problem, advice := health.Text(i, board)
		w.Open("", '{')
		w.Text("problem", problem)
		w.Text("advice", advice)
		w.Flag("now", watch.Now>>i&1 != 0)
		w.Number("ago_s", (milliseconds()-watch.Last[i])/1000)
		w.Close('}')
	}
	w.Close(']')
	w.Close('}')
}
