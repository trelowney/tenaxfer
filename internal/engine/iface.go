package engine

import (
	"fmt"
	"net"
	"syscall"
)

// NetIface = síťové rozhraní pro výběr v UI.
type NetIface struct {
	Name  string   `json:"name"`  // jméno ve Windows ("Ethernet 3") – podle něj se ukládá
	Desc  string   `json:"desc"`  // popis adaptéru ("Apple Mobile Device Ethernet")
	Addrs []string `json:"addrs"` // aktuální IPv4
	Up    bool     `json:"up"`
}

// ifaceDialer: když je zvolené rozhraní, spojení se naváže na jeho IPv4 (zjišťuje se při KAŽDÉM
// připojení – hotspot po návratu může mít jinou IP) a na Windows navíc IP_UNICAST_IF,
// aby Windows poslalo pakety opravdu tudy, ne podle výchozí trasy.
func ifaceDialer(name, desc string, d *net.Dialer) (network string, err error) {
	if name == "" {
		return "tcp", nil
	}
	ifc, err := net.InterfaceByName(name)
	if err != nil && desc != "" {
		// Windows mohlo adaptér po novém připojení přejmenovat ("Ethernet 3" → "Ethernet 4") – hledat podle popisu
		for _, n := range listIfaces() {
			if n.Desc == desc {
				ifc, err = net.InterfaceByName(n.Name)
				break
			}
		}
	}
	if err != nil {
		return "", fmt.Errorf("síťové rozhraní „%s“ nenalezeno (odpojené?)", name)
	}
	if ifc.Flags&net.FlagUp == 0 {
		return "", fmt.Errorf("síťové rozhraní „%s“ není připojené", name)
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
		return "", fmt.Errorf("síťové rozhraní „%s“ zatím nemá IP adresu", name)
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
	if s.Interface == "-" { // výslovně "automaticky" i když je globálně něco zvolené
		return "", ""
	}
	if s.Interface != "" {
		return s.Interface, s.IfaceDesc
	}
	st := e.Settings()
	return st.Interface, st.InterfaceDesc
}

var testDescs map[string]string // testy: podvržené popisy adaptérů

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
