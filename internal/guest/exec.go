package guest

const ExecUsage = "timmy [compose] exec [-it|-T] NAME COMMAND [ARG...]"

// Exec describes a process in a running container. Compose uses a terminal
// by default. With -T the process gets closed stdin unless -i was specified.
type Exec struct {
	Name             []byte
	Args             [MaxArgs][]byte
	Count            int
	TTY, Interactive bool
}

func (e *Exec) Parse(src []byte, compose bool) string {
	*e = Exec{TTY: compose}
	if len(src) > MaxConfig {
		return "command too long"
	}
	for {
		word, left, err := next(src)
		if err != "" {
			return err
		}
		if word == nil {
			break
		}
		src = left
		if e.Name == nil {
			switch string(word) {
			case "-it", "-ti":
				e.TTY, e.Interactive = true, true
			case "-t", "--tty":
				e.TTY = true
			case "-i", "--interactive":
				e.Interactive = true
			case "-T", "--no-TTY":
				e.TTY = false
			default:
				if !nameOK(word, 48) || word[0] == '-' {
					return ExecUsage
				}
				e.Name = word
			}
		} else {
			if e.Count == MaxArgs {
				return "too many arguments"
			}
			e.Args[e.Count] = word
			e.Count++
		}
	}
	if e.Count == 0 || len(e.Args[0]) == 0 {
		return ExecUsage
	}
	e.Interactive = e.Interactive || e.TTY
	return ""
}

const (
	ExecWait = iota
	ExecAccept
	ExecInput
	ExecOutput
	ExecDone
)
