package lazer

import (
	"net/url"
	"testing"
)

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

func TestProfileCoverURL(t *testing.T) {
	const origin = "https://osu.ppy.sh"
	for _, test := range []struct{ source, localPath, upstream string }{
		{"https://storage.gatari.pw/cover.jpg", "/profile-covers/custom/cover.jpg", "https://storage.gatari.pw/cover.jpg"},
		{"https://osugatari.ru/static/images/covers/c3.jpg", "/profile-covers/standard/c3.jpg", "https://osugatari.ru/static/images/covers/c3.jpg"},
		{"https://storage.gatari.pw.example/cover.jpg", "/assets/default-avatar.png", ""},
	} {
		local := profileCoverURL(origin, test.source)
		if local != origin+test.localPath {
			t.Fatalf("cover URL for %q = %q", test.source, local)
		}
		if test.upstream == "" {
			continue
		}
		image, err := url.Parse(local)
		if err != nil {
			t.Fatal(err)
		}
		upstream, ok := profileImageUpstream(image.Path, image.RawQuery)
		if !Handles(image.Path) || !ok || upstream.String() != test.upstream {
			t.Fatalf("no matching image route for %q", local)
		}
	}
}
