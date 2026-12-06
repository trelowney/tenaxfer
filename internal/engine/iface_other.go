//go:build !windows

package engine

import (
	"net"
	"sort"
)

func bindToIface(fd uintptr, idx int) error { return nil } // Linux: LocalAddr is enough (tests)

func ListInterfaces() []NetIface {
	ifs, _ := net.Interfaces()
	var out []NetIface
	for _, ifc := range ifs {
		n := NetIface{Name: ifc.Name, Up: ifc.Flags&net.FlagUp != 0}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				n.Addrs = append(n.Addrs, ipn.IP.String())
			}
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
