package main

import (
	"net/url"
	"testing"
)

const (
	listShot = "0a1b2c3d-1111-4222-8333-444455556666"
	formShot = "9f8e7d6c-1111-4222-8333-444455556666"
)

func TestScreenshotsInADescription(t *testing.T) {
	images := pullImages(`### The list
<img width="800" height="416" alt="invoice &amp; list" src="https://github.com/user-attachments/assets/` + listShot + `" />
![the form](https://user-images.githubusercontent.com/12/34-` + formShot + `.png)
![again](https://github.com/user-attachments/assets/` + listShot + `)
![build](https://badges.example.com/` + formShot + `.svg)
<!-- <img src="https://github.com/user-attachments/assets/11111111-1111-4222-8333-444455556666"> -->`)
	if len(images) != 2 {
		t.Fatalf("found %+v", images)
	}
	if one := images[0]; one.ID != "0a1b2c3d" || one.Alt != "invoice & list" || one.Width != 800 || one.Height != 416 {
		t.Errorf("first is %+v", one)
	}
	if two := images[1]; two.ID != "9f8e7d6c" || two.Alt != "the form" {
		t.Errorf("second is %+v", two)
	}

	signed := "https://private-user-images.githubusercontent.com/12/34-" + listShot + ".png?jwt=abc&x=1"
	rendered := `<a href="x"><img alt="other" src="https://example.com/a.png"></a><img width="800" src="https://private-user-images.githubusercontent.com/12/34-` + listShot + `.png?jwt=abc&amp;x=1">`
	if got := signedImage(rendered, images[0]); got != signed {
		t.Errorf("signed address %q", got)
	}
	if got := signedImage(rendered, images[1]); got != images[1].URL {
		t.Errorf("one that is not signed is read at %q", got)
	}
}

func TestWhereAScreenshotIsFetchedFrom(t *testing.T) {
	for at, want := range map[string]bool{
		"https://github.com/user-attachments/assets/x":                       true,
		"https://private-user-images.githubusercontent.com/1/2.png":          true,
		"https://github-production-user-asset-6210df.s3.amazonaws.com/1.png": true,
		"http://github.com/user-attachments/assets/x":                        false,
		"https://githubusercontent.com.example.com/1.png":                    false,
		"https://someone.s3.amazonaws.com/1.png":                             false,
		"https://127.0.0.1/1.png":                                            false,
	} {
		parsed, _ := url.Parse(at)
		if imageHost(parsed) != want {
			t.Errorf("%s: %v", at, !want)
		}
	}
	for text, want := range map[string]string{"\x89PNG\r\n\x1a\n": "image/png", "<svg xmlns='x'><script/></svg>": "", "<html>": "", "": ""} {
		if got := imageType([]byte(text)); got != want {
			t.Errorf("%q is %q", text, got)
		}
	}
}
