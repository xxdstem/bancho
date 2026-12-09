package lazer

import "testing"

func TestRippleCoverURL(t *testing.T) {
	for _, test := range []struct {
		name       string
		background string
		thumbnail  string
		want       string
	}{
		{"custom cover", "https://storage.gatari.pw/cover.jpg", "https://storage.gatari.pw/cover_small.jpg", "https://storage.gatari.pw/cover.jpg"},
		{"standard cover", "/static/images/covers/c3.jpg", "/static/images/covers/c3_small.jpg", "https://osugatari.ru/static/images/covers/c3.jpg"},
		{"thumbnail fallback", "", "/static/images/covers/c2_small.jpg", "https://osugatari.ru/static/images/covers/c2_small.jpg"},
		{"invalid background", "file:///cover.jpg", "https://storage.gatari.pw/cover_small.jpg", "https://storage.gatari.pw/cover_small.jpg"},
		{"absent cover", "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := rippleCoverURL(test.background, test.thumbnail); got != test.want {
				t.Fatalf("cover URL = %q, want %q", got, test.want)
			}
		})
	}
}
