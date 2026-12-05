package main

import "testing"

func TestFitRect(t *testing.T) {
	primary := rect{0, 0, 1920, 1040}      // hlavní 1920×1080 bez hlavního panelu
	second := rect{1920, -200, 4480, 1240} // vpravo 2560×1440, posunutý výš
	left := rect{-1280, 0, 0, 984}         // vlevo 1280×1024
	all := []rect{primary, second, left}

	cases := []struct {
		name   string
		saved  rect
		mons   []rect
		want   rect
		onSame bool
	}{
		{"na druhém monitoru, připojený", rect{2100, 100, 3300, 900}, all, rect{2100, 100, 3300, 900}, true},
		{"na levém monitoru (záporné x)", rect{-1200, 50, -200, 700}, all, rect{-1200, 50, -200, 700}, true},
		{"druhý monitor odpojený → střed hlavního", rect{2100, 100, 3300, 900}, []rect{primary}, rect{360, 120, 1560, 920}, false},
		{"větší než hlavní → zmenšit na hlavní", rect{2000, 0, 4400, 1400}, []rect{primary}, rect{0, 0, 1920, 1040}, false},
		{"přečuhuje dolů → posunout nahoru", rect{100, 600, 1300, 1400}, all, rect{100, 240, 1300, 1040}, true},
		{"titulek nad horním okrajem → nepatří nikam → hlavní", rect{100, -500, 1300, 300}, []rect{primary}, rect{360, 120, 1560, 920}, false},
	}
	for _, c := range cases {
		got, same := fitRect(c.saved, c.mons, primary)
		if got != c.want || same != c.onSame {
			t.Errorf("%s: dostal %+v (%v), čekal %+v (%v)", c.name, got, same, c.want, c.onSame)
		}
	}
}
