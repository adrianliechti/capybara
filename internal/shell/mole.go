package shell

// MoleCommand is what follows mole on a command line.
type MoleCommand struct {
	Action []byte // join, ports, leave or nothing
	Rest   []byte // of join: SERVER TOKEN [/CA-FILE], of ports: the list or off
}

const (
	moleToken = 64 // hexadecimal digits
	molePorts = 32 // that Mole takes from one machine
	moleName  = 64 // bytes in the name of a port
)

// ParseMole accepts only what the program that enrolls the machine can use.
func ParseMole(args []byte) (MoleCommand, bool) {
	var c MoleCommand
	c.Action, args = word(args)
	c.Rest = trim(args)
	switch string(c.Action) {
	case "", "leave":
		return c, len(c.Rest) == 0
	case "ports":
		return c, len(c.Rest) == 0 || string(c.Rest) == "off" || molePortList(c.Rest)
	case "join":
	default:
		return c, false
	}
	server, args := word(args)
	token, args := word(args)
	ca, args := word(args)
	const scheme = "https://"
	if len(server) <= len(scheme) || string(server[:len(scheme)]) != scheme || len(token) != moleToken ||
		len(ca) != 0 && ca[0] != '/' || len(trim(args)) != 0 {
		return c, false
	}
	for _, b := range token {
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return c, false
		}
	}
	return c, true
}

// molePortList checks a list such as 8080=Shop,5432. A name can have spaces,
// but not around it. No port may be there twice.
func molePortList(b []byte) bool {
	var seen [molePorts]int
	for n := 0; ; n++ {
		port, digits := 0, 0
		for digits < len(b) && b[digits] >= '0' && b[digits] <= '9' && digits < 5 {
			port = port*10 + int(b[digits]-'0')
			digits++
		}
		if n == molePorts || port == 0 || port > 65535 || b[0] == '0' {
			return false
		}
		for _, other := range seen[:n] {
			if other == port {
				return false
			}
		}
		seen[n] = port
		b = b[digits:]
		if len(b) != 0 && b[0] == '=' {
			b = b[1:]
			size := 0
			for size < len(b) && b[size] != ',' {
				if b[size] < ' ' || b[size] > '~' {
					return false
				}
				size++
			}
			if size == 0 || size > moleName || b[0] == ' ' || b[size-1] == ' ' {
				return false
			}
			b = b[size:]
		}
		if len(b) == 0 {
			return true
		}
		if b[0] != ',' || len(b) == 1 {
			return false
		}
		b = b[1:]
	}
}
