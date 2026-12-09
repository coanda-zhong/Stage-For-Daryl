//go:build windows

package winapi

import "testing"

func TestDesktopClickGesture(t *testing.T) {
	var g desktopClickGesture

	// Short click succeeds and preserves down/up points, popup state, and top windows.
	g.down(Point{X: 100, Y: 100}, 1000, HWND(11), Rect{Left: 90, Top: 90, Right: 200, Bottom: 200}, HWND(33), 2, true)
	c, ok := g.up(Point{X: 102, Y: 101}, 1050, HWND(22))
	if !ok || c.DownPt != (Point{X: 100, Y: 100}) || c.UpPt != (Point{X: 102, Y: 101}) || c.DownTop != HWND(11) || c.DownFg != HWND(33) || c.DownDesktopSel != 2 || c.UpTop != HWND(22) || !c.DownPopup {
		t.Fatalf("short click = %+v, ok=%v", c, ok)
	}

	// Drag is rejected.
	g.down(Point{X: 200, Y: 200}, 2000, HWND(11), Rect{}, 0, 0, false)
	if _, ok := g.up(Point{X: 220, Y: 200}, 2100, HWND(11)); ok {
		t.Fatal("drag should be rejected")
	}

	// Long press is rejected.
	g.down(Point{X: 400, Y: 400}, 4000, HWND(11), Rect{}, 0, 0, false)
	if _, ok := g.up(Point{X: 400, Y: 400}, 4900, HWND(11)); ok {
		t.Fatal("long press should be rejected")
	}

	// Unpaired up is ignored.
	if _, ok := g.up(Point{X: 400, Y: 400}, 5000, HWND(11)); ok {
		t.Fatal("unpaired up should be rejected")
	}
}

func TestIsSoftwareGPUName(t *testing.T) {
	if IsSoftwareGPUName("NVIDIA GeForce GTX 1050 Ti") {
		t.Fatal("hardware GPU flagged as software")
	}
	if !IsSoftwareGPUName("Microsoft Basic Display Adapter") {
		t.Fatal("Microsoft Basic Display Adapter not flagged as software")
	}
	if !IsSoftwareGPUName("") {
		t.Fatal("empty GPU name not flagged as software")
	}
}

func TestParseIconResource(t *testing.T) {
	cases := []struct {
		in   string
		path string
		idx  int
	}{
		{`C:\Users\me\Google Profile.ico,0`, `C:\Users\me\Google Profile.ico`, 0},
		{`"C:\Program Files\App\app.exe",-101`, `C:\Program Files\App\app.exe`, -101},
		{`C:\Icons\plain.ico`, `C:\Icons\plain.ico`, 0},
		{`C:\Folder,WithComma\icon.ico,2`, `C:\Folder,WithComma\icon.ico`, 2},
	}
	for _, tc := range cases {
		p, idx := ParseIconResource(tc.in)
		if p != tc.path || idx != tc.idx {
			t.Fatalf("ParseIconResource(%q) = (%q, %d), want (%q, %d)", tc.in, p, idx, tc.path, tc.idx)
		}
	}
}
