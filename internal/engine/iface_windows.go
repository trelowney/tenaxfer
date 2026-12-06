//go:build windows

package engine

import (
	"encoding/binary"
	"net"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"
)

const ipUnicastIf = 31 // IP_UNICAST_IF (IPPROTO_IP), index v network byte order

func bindToIface(fd uintptr, idx int) error {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(idx))
	v := *(*int32)(unsafe.Pointer(&b[0]))
	return windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, ipUnicastIf, int(v))
}

// ListInterfaces: name + adapter description (GetAdaptersAddresses) + IPv4.
func ListInterfaces() []NetIface {
	desc := map[string]string{}
	var size uint32 = 15000
	for i := 0; i < 3; i++ {
		buf := make([]byte, size)
		aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER, 0, aa, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err == nil {
			for a := aa; a != nil; a = a.Next {
				desc[windows.UTF16PtrToString(a.FriendlyName)] = windows.UTF16PtrToString(a.Description)
			}
		}
		break
	}
	return listWith(desc)
}

func listWith(desc map[string]string) []NetIface {
	ifs, _ := net.Interfaces()
	var out []NetIface
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		n := NetIface{Name: ifc.Name, Desc: desc[ifc.Name], Up: ifc.Flags&net.FlagUp != 0}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLinkLocalUnicast() {
				n.Addrs = append(n.Addrs, ipn.IP.String())
			}
		}
		if len(n.Addrs) == 0 && !n.Up {
			continue
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if (len(out[i].Addrs) > 0) != (len(out[j].Addrs) > 0) {
			return len(out[i].Addrs) > 0
		}
		return out[i].Name < out[j].Name
	})
	return out
}
