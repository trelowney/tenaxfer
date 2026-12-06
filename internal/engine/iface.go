package engine

import (
	"net"
	"syscall"
)

// NetIface = a network interface for selection in the UI.
type NetIface struct {
	Name  string   `json:"name"`  // Windows name ("Ethernet 3") – stored by this
	Desc  string   `json:"desc"`  // adapter description ("Apple Mobile Device Ethernet")
	Addrs []string `json:"addrs"` // current IPv4
	Up    bool     `json:"up"`
}

// ifaceDialer: with an interface chosen, connections bind to its IPv4 (resolved on EVERY
// connect – a hotspot may have a different IP after coming back) and on Windows also IP_UNICAST_IF,
// so Windows really sends the packets that way, not along the default route.
func ifaceDialer(name, desc string, d *net.Dialer) (network string, err error) {
	if name == "" {
		return "tcp", nil
	}
	ifc, err := net.InterfaceByName(name)
	if err != nil && desc != "" {
		// Windows may have renamed the adapter after reconnecting ("Ethernet 3" → "Ethernet 4") – look it up by description
		for _, n := range listIfaces() {
			if n.Desc == desc {
				ifc, err = net.InterfaceByName(n.Name)
				break
			}
		}
	}
	if err != nil {
		return "", Errf("network interface “%s” not found (disconnected?)", name)
	}
	if ifc.Flags&net.FlagUp == 0 {
		return "", Errf("network interface “%s” is not connected", name)
	}
	addrs, _ := ifc.Addrs()
	var ip net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
			ip = n.IP.To4()
			break
		}
	}
	if ip == nil {
		return "", Errf("network interface “%s” has no IP address yet", name)
	}
	d.LocalAddr = &net.TCPAddr{IP: ip}
	idx := ifc.Index
	d.Control = func(network, address string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) { serr = bindToIface(fd, idx) }); err != nil {
			return err
		}
		return serr
	}
	return "tcp4", nil
}

func (e *Engine) ifaceFor(s Server) (string, string) {
	if s.Interface == "-" { // explicitly "automatic" even when something is chosen globally
		return "", ""
	}
	if s.Interface != "" {
		return s.Interface, s.IfaceDesc
	}
	st := e.Settings()
	return st.Interface, st.InterfaceDesc
}

var testDescs map[string]string // tests: faked adapter descriptions

func listIfaces() []NetIface {
	l := ListInterfaces()
	if testDescs != nil {
		for i := range l {
			l[i].Desc = testDescs[l[i].Name]
		}
	}
	return l
}

func (e *Engine) dialOpts(s Server) timeouts {
	st := e.Settings()
	t := timeoutsFrom(st)
	t.iface, t.ifaceDesc = e.ifaceFor(s)
	t.usage = e.usage.counter
	if s.Interface == "" && st.Interface != "" {
		if st.FallbackIface != "" && e.FallbackActive() {
			t.iface, t.ifaceDesc = st.FallbackIface, st.FallbackIfaceDesc
		} else {
			t.primary = true
			t.result = e.ifaceResult
		}
	}
	return t
}
