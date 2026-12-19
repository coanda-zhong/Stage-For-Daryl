//go:build windows

package catalog

import "testing"

func TestIsBrowserPopup(t *testing.T) {
	mainChrome := popupCandidate{
		hwnd:        1,
		pid:         100,
		class:       "Chrome_WidgetWin_1",
		appID:       "Chrome.UserData.Profile1",
		displayName: "Profile1 - Chrome",
		dipW:        1400,
		dipH:        900,
	}

	cases := []struct {
		name string
		cand popupCandidate
		all  []popupCandidate
		want bool
	}{
		{
			name: "Bitwarden extension _crx_ popup alongside Chrome",
			cand: popupCandidate{
				hwnd:        2,
				pid:         100,
				class:       "Chrome_WidgetWin_1",
				appID:       "Chrome._crx_nngceckbapebfimnlniiiahkandclblb",
				displayName: "Bitwarden",
				dipW:        380,
				dipH:        600,
			},
			all:  []popupCandidate{mainChrome},
			want: true,
		},
		{
			name: "Extension popup before AppID is published",
			cand: popupCandidate{
				hwnd:  3,
				pid:   100,
				class: "Chrome_WidgetWin_1",
				dipW:  380,
				dipH:  600,
			},
			all:  []popupCandidate{mainChrome},
			want: true,
		},
		{
			name: "OAuth popup sharing browser AppID",
			cand: popupCandidate{
				hwnd:  4,
				pid:   100,
				class: "Chrome_WidgetWin_1",
				appID: "Chrome.UserData.Profile1",
				dipW:  500,
				dipH:  660,
			},
			all:  []popupCandidate{mainChrome},
			want: true,
		},
		{
			name: "Separate named Chrome profile window stays managed",
			cand: popupCandidate{
				hwnd:        5,
				pid:         100,
				class:       "Chrome_WidgetWin_1",
				appID:       "Chrome.UserData.Profile2",
				displayName: "coanda - Chrome",
				dipW:        520,
				dipH:        700,
			},
			all:  []popupCandidate{mainChrome},
			want: false,
		},
		{
			name: "Full-size installed PWA stays managed",
			cand: popupCandidate{
				hwnd:        6,
				pid:         100,
				class:       "Chrome_WidgetWin_1",
				appID:       "Chrome._crx_youtube123",
				displayName: "YouTube",
				dipW:        1100,
				dipH:        760,
			},
			all:  []popupCandidate{mainChrome},
			want: false,
		},
		{
			name: "Standalone extension window with no sibling stays managed",
			cand: popupCandidate{
				hwnd:  7,
				pid:   200,
				class: "Chrome_WidgetWin_1",
				appID: "Chrome._crx_nngceckbapebfimnlniiiahkandclblb",
				dipW:  380,
				dipH:  600,
			},
			all:  []popupCandidate{mainChrome},
			want: false,
		},
		{
			name: "Maximized extension popup stays managed",
			cand: popupCandidate{
				hwnd:   8,
				pid:    100,
				class:  "Chrome_WidgetWin_1",
				appID:  "Chrome._crx_nngceckbapebfimnlniiiahkandclblb",
				zoomed: true,
				dipW:   380,
				dipH:   600,
			},
			all:  []popupCandidate{mainChrome},
			want: false,
		},
		{
			name: "Non-browser window is unaffected",
			cand: popupCandidate{
				hwnd:  9,
				pid:   100,
				class: "Notepad",
				dipW:  380,
				dipH:  600,
			},
			all:  []popupCandidate{mainChrome},
			want: false,
		},
	}

	for _, tc := range cases {
		all := append([]popupCandidate{tc.cand}, tc.all...)
		if got := isBrowserPopup(tc.cand, all); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExcludedGhostClass(t *testing.T) {
	if !excludedClasses["Ghost"] {
		t.Fatal(`excludedClasses["Ghost"] must be true so DWM Not-Responding proxy windows do not duplicate cards`)
	}
}
