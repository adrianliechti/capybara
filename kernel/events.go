//go:build baremetal

package main

// Only explicit system events enter this log. The console, commands, guest
// output and SSH replies have separate buffers and can contain secrets.
// CPU 0 publishes a complete line after any disk I/O has finished.
type eventLine struct {
	data    [512]byte
	n       int
	warning bool
}

func (l *eventLine) text(s string)   { l.n += copy(l.data[l.n:], s) }
func (l *eventLine) bytes(b []byte)  { l.n += copy(l.data[l.n:], b) }
func (l *eventLine) number(v uint64) { l.n += decimal(l.data[l.n:], v) }

func (l *eventLine) record() {
	var prefix [24]byte
	prefix[0] = '['
	n := 1 + decimal(prefix[1:], system.nanoseconds(counter())/1e9-startedAt)
	n += copy(prefix[n:], "s] ")
	remote.events.Add(prefix[:n], l.data[:l.n])
}

// The recovery console is line oriented and has a 64 KiB reply buffer.
// /bin/system can read the whole ring through controlEvents.
func printEvents() {
	first, rest := remote.events.Last(50)
	printBytes(first)
	printBytes(rest)
}

// The Go console still reports hotplug events. The host shell owns its
// editable line, so only problems should interrupt it or the startup prompt.
func (l *eventLine) diskNotice(secondary bool) bool {
	l.record()
	if !l.warning && hasHostShell() && (!greeted || attached != nil && (attached.hostShell() || attached.asks)) {
		return false
	}
	if secondary {
		put('\n')
	}
	printBytes(l.data[:l.n])
	put('\n')
	return true
}
