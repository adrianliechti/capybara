//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/vm"
)

const nfsPort = 2049

// Tags are never reused during a worker's lifetime. Revoking an export or
// changing a disk cannot redirect existing handles, even for the same name.
var export nfsService

type nfsService struct {
	worker   *process
	shares   [256]*fileShare // tag zero is reserved for virtual directories
	serial   int
	change   uint32
	modified uint64
}

func (v *nfsService) release() {
	for _, s := range v.shares[:v.serial+1] {
		if s != nil {
			s.release()
		}
	}
	*v = nfsService{}
}

func (v *nfsService) moved(m *external, from, to []byte) {
	for _, s := range v.shares[:v.serial+1] {
		if s != nil {
			s.moved(m, from, to)
		}
	}
}

func nfsCommand(args []byte) {
	v := &export
	cmd, valid := shell.ParseNFS(args)
	if !valid {
		commandError("usage: nfs [on|off], nfs add NAME /DIR IP|CIDR|*, nfs add / IP|CIDR|*, nfs remove NAME\n")
		return
	}
	switch string(cmd.Action) {
	case "off":
		if v.worker != nil {
			v.worker.end()
		}
		printText("NFS is off.\n")
		return
	case "on":
		if v.worker != nil {
			break
		}
		if !network.Up() {
			commandError("network offline\n")
			return
		}
		if network.Listens(nfsPort) {
			commandError("TCP port 2049 is in use.\n")
			return
		}
		v.modified = fileTime()
		v.worker = launch([]byte("nfsd"), nil, []byte("nfsd"), []byte("2049"))
		if v.worker == nil {
			v.release()
			commandShell().Failed = true
			return
		}
		v.worker.silent = true
	case "add", "remove":
		if v.worker == nil {
			commandError("Start the service with nfs on first.\n")
			return
		}
		if !v.configure(cmd) {
			return
		}
		v.change++
		v.modified = fileTime()
	}
	v.report()
}

func (v *nfsService) insert(s *fileShare) {
	v.serial++
	s.tag = uint32(v.serial) << fs.ShareShift
	v.shares[v.serial] = s
}

func (v *nfsService) configure(cmd shell.NFSCommand) bool {
	for i, s := range v.shares[:v.serial+1] {
		if s == nil || s.diskIndex != 0 || string(cmd.Name) != string(s.label[:s.length]) {
			continue
		}
		if string(cmd.Action) != "remove" {
			commandError("NFS name already in use.\n")
			return false
		}
		v.shares[i] = nil
		s.release()
		if string(cmd.Name) == "/" {
			for j, m := range v.shares[:v.serial+1] {
				if m != nil && m.diskIndex != 0 {
					v.shares[j] = nil
					m.release()
				}
			}
		}
		return true
	}
	if string(cmd.Action) == "remove" {
		commandError("No such NFS export.\n")
		return false
	}
	if v.serial+1 == len(v.shares) {
		commandError("NFS export limit reached. Restart with nfs off and nfs on.\n")
		return false
	}
	s := (*fileShare)(kernelPages(1))
	if s == nil {
		commandError("Out of memory.\n")
		return false
	}
	s.length = copy(s.label[:], cmd.Name)
	s.clientLen = copy(s.client[:], cmd.Client)
	s.network, s.mask = netstack.IP(cmd.Network), netstack.IP(cmd.Mask)
	if !s.prepare(cmd.Dir) {
		s.release()
		return false
	}
	v.insert(s)
	return true
}

func (v *nfsService) report() {
	if v.worker == nil {
		printText("NFS is off. Use nfs on to start.\n")
		return
	}
	printText("NFSv4.2 on TCP 2049")
	if !network.Listens(nfsPort) {
		printText(" (starting)")
	}
	printText("\nMount ")
	printIP(network.Address)
	printText(":/ with vers=4.2,sec=sys. No login or encryption. Use a firewall.\n")
	count := 0
	for _, s := range v.shares[:v.serial+1] {
		if s == nil || s.diskIndex != 0 {
			continue
		}
		count++
		printText("  /")
		if !s.whole() {
			printBytes(s.label[:s.length])
		}
		printText("  ")
		printBytes(s.name[:s.n])
		printText("  ")
		printBytes(s.client[:s.clientLen])
		t, _, valid := s.mount()
		if !valid {
			printText("  stale")
		} else if t.readOnly() {
			printText("  read-only")
		} else {
			printText("  read-write")
		}
		put('\n')
	}
	if count == 0 {
		printText("No exports. Use nfs add NAME /DIR IP|CIDR|*.\n")
	}
}

func (v *nfsService) allowed(ip netstack.IP) bool {
	for _, s := range v.shares[:v.serial+1] {
		if s != nil && s.diskIndex == 0 && s.allowed(ip) {
			return true
		}
	}
	return false
}

func (v *nfsService) named(peer netstack.IP, name []byte) *fileShare {
	for _, s := range v.shares[:v.serial+1] {
		if s != nil && s.diskIndex == 0 && s.allowed(peer) && string(name) == string(s.label[:s.length]) {
			return s
		}
	}
	return nil
}

// A peer can have several mounts with different rules. Check even direct
// filehandle use and old TCP connections against the current grants.
func (v *nfsService) files(th *thread) uint64 {
	x := &th.x
	p := v.worker
	f := p.file(x[0] >> 32)
	if f == nil || f.kind != socketFile || f.unix != nil || p.network.Protocol(f.id) != netstack.TCP || p.network.Local(f.id).Port != nfsPort {
		return accessDenied
	}
	peer, why := p.network.Peer(f.id)
	if why != 0 || !v.allowed(peer.IP) {
		return accessDenied
	}
	op, id := uint64(uint32(x[1])), uint32(x[1]>>fs.HostInstanceShift)
	var component [fs.HostName + 1]byte
	n, err := p.userString(x[2], component[:])
	if err != 0 {
		return err
	}
	name := component[:n]
	var list []fs.HostEntry
	if op == fs.HostStat || op == fs.HostReadDir {
		const stride = uint64(unsafe.Sizeof(fs.HostEntry{}))
		if x[5] < stride || x[5] > stride*256 || x[5]%stride != 0 || x[4]&7 != 0 {
			return invalid
		}
		b := p.user(x[4], x[5], vm.Write)
		if b == nil {
			return badAddress
		}
		list = unsafe.Slice((*fs.HostEntry)(unsafe.Pointer(&b[0])), x[5]/stride)
	}
	root := v.named(peer.IP, []byte("/"))
	switch id {
	case fs.ShareRoot:
		return v.top(th, peer.IP, root, op, name, list)
	case mountDirID, uuidDirID:
		if root == nil {
			return staleHandle
		}
		return v.disks(th, root, id, op, name, list)
	}
	s := v.shares[id>>fs.ShareShift]
	if s == nil || !s.allowed(peer.IP) {
		return staleHandle
	}
	id &= fs.ShareMask
	if id == fs.ShareRoot {
		if op == fs.HostStat && string(name) == ".." {
			if s == root {
				return noEntry
			}
			if s.diskIndex != 0 {
				return v.directory(s.parent, &list[0])
			}
			return v.top(th, peer.IP, root, op, nil, list)
		}
		if s == root && (op == fs.HostStat || op == fs.HostReadDir) {
			return v.top(th, peer.IP, root, op, name, list)
		}
	}
	return s.files(th, peer.IP, id, name, list)
}
