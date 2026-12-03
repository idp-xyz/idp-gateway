package main

import "testing"

func TestUIFileRefusesWhatIsNotAPage(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"/../x.html", "/a\\b.html", "/note.txt", "/.hidden.html", ""} {
		if _, err := uiFile(dir, p); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
}
