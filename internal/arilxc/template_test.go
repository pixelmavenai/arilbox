package arilxc

import "testing"

func TestTemplateImageRelease(t *testing.T) {
	want := map[string]string{
		"debian/13":    "trixie",
		"ubuntu/24.04": "noble",
		"almalinux/10": "10",
		"alpine/edge":  "edge",
	}
	for _, tpl := range AllowedTemplates() {
		w, ok := want[tpl.String()]
		if !ok {
			t.Errorf("allowed template %s has no expected image release in this test", tpl)
			continue
		}
		if got := tpl.ImageRelease(); got != w {
			t.Errorf("%s.ImageRelease() = %q, want %q", tpl, got, w)
		}
	}
}
