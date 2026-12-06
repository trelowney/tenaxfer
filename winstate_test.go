package main

import "testing"

func TestFitRect(t *testing.T) {
	primary := rect{0, 0, 1920, 1040}      // primary 1920×1080 without the taskbar
	second := rect{1920, -200, 4480, 1240} // right 2560×1440, shifted up
	left := rect{-1280, 0, 0, 984}         // vlevo 1280×1024
	all := []rect{primary, second, left}

	cases := []struct {
		name   string
		saved  rect
		mons   []rect
		want   rect
		onSame bool
	}{
		{"on the second monitor, connected", rect{2100, 100, 3300, 900}, all, rect{2100, 100, 3300, 900}, true},
		{"on the left monitor (negative x)", rect{-1200, 50, -200, 700}, all, rect{-1200, 50, -200, 700}, true},
		{"second monitor disconnected → centre of primary", rect{2100, 100, 3300, 900}, []rect{primary}, rect{360, 120, 1560, 920}, false},
		{"bigger than primary → shrink to primary", rect{2000, 0, 4400, 1400}, []rect{primary}, rect{0, 0, 1920, 1040}, false},
		{"sticks out at the bottom → move up", rect{100, 600, 1300, 1400}, all, rect{100, 240, 1300, 1040}, true},
		{"title above the top edge → belongs nowhere → primary", rect{100, -500, 1300, 300}, []rect{primary}, rect{360, 120, 1560, 920}, false},
	}
	for _, c := range cases {
		got, same := fitRect(c.saved, c.mons, primary)
		if got != c.want || same != c.onSame {
			t.Errorf("%s: got %+v (%v), want %+v (%v)", c.name, got, same, c.want, c.onSame)
		}
	}
}
