package guest

// Only non-secret options are part of the launch command. The launcher
// reads the token from its own console, outside the shell's line history.
type Login struct {
	Action, Server, User []byte
	Stdin                bool
}

const LoginUsage = "timmy login [-u USER] [--password-stdin] [REGISTRY] | timmy logout [REGISTRY]"

const (
	MaxRegistry   = 255
	MaxCredential = 8192
)
const (
	AuthRead = iota
	AuthWrite
	AuthDelete
)

func (l *Login) Parse(action, args []byte) string {
	*l = Login{Action: action}
	for len(args) > 0 {
		word, left := cut(args, ' ')
		args = left
		if len(word) == 0 {
			continue
		}
		flag, value := cut(word, '=')
		switch string(flag) {
		case "-u", "--username":
			if value == nil {
				for len(args) > 0 && args[0] == ' ' {
					args = args[1:]
				}
				value, args = cut(args, ' ')
			}
			if len(value) == 0 || l.User != nil || string(action) != "login" {
				return LoginUsage
			}
			l.User = value
		case "--password-stdin":
			if value != nil || l.Stdin || string(action) != "login" {
				return LoginUsage
			}
			l.Stdin = true
		default:
			if word[0] == '-' || l.Server != nil || len(word) > MaxRegistry {
				return LoginUsage
			}
			l.Server = word
		}
	}
	if l.Stdin && len(l.User) == 0 {
		return "specify -u USER with --password-stdin"
	}
	return ""
}
