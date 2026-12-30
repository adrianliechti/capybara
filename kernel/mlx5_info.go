//go:build baremetal && pcmlx5 && mlx5info && !mlx5check

package main

const connectXCheck = false
const connectXInfo = true

// Firmware initialization and teardown still use the command queue.
// This image never opens Ethernet queues or attaches a network stack.
func (n *connectXNIC) run() string {
	up, why := n.Uplink()
	if why != "" {
		return why
	}
	if up {
		printText("ConnectX physical uplink up")
		why = n.printSpeed()
	} else {
		printText("ConnectX physical uplink down")
	}
	put('\n')
	if why == "" {
		n.printLink()
	}
	return why
}

func checkNetworkCPU(uint32) {}
