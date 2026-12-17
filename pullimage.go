package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The screenshots an author put in a pull request's description are the only
// pictures of the interface a walkthrough shows: they are what the change
// looks like, where a drawing made from its code would be a guess.
//
// Only images uploaded to GitHub are fetched. One hosted elsewhere, such as a
// badge, stays a link, so that opening a pull request asks no other site for
// anything.

// pullImage is one screenshot. ID is the start of the name GitHub gave the
// upload, which stays the same while the description around it is edited.
type pullImage struct {
	ID     string `json:"id"`
	Alt    string `json:"alt,omitempty"`
	URL    string `json:"url"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	upload string
}

const uploadID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var (
	imageMarkup = regexp.MustCompile(`(?is)<img\s[^>]*>|!\[([^\]]*)\]\((https://[^\s)]+)[^)]*\)`)
	imageAttr   = regexp.MustCompile(`(?is)\b(src|alt|width|height)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	imageUpload = regexp.MustCompile(`^https://(?:github\.com/(?:user-attachments/assets|[^/]+/[^/]+/assets/\d+)/|(?:private-)?user-images\.githubusercontent\.com/\d+/\d+-)(` + uploadID + `)(?:[.?].*)?$`)
	imageSource = regexp.MustCompile(`(?is)<img\s[^>]*?\bsrc="([^"]+)"`)
)

// pullImages are the screenshots in a description, in order, each once.
func pullImages(body string) []pullImage {
	images, seen := []pullImage{}, map[string]bool{}
	for _, found := range imageMarkup.FindAllStringSubmatch(htmlComment.ReplaceAllString(body, ""), -1) {
		image := pullImage{Alt: found[1], URL: found[2]}
		if image.URL == "" {
			for _, attr := range imageAttr.FindAllStringSubmatch(found[0], -1) {
				value := html.UnescapeString(attr[2] + attr[3])
				switch strings.ToLower(attr[1]) {
				case "src":
					image.URL = value
				case "alt":
					image.Alt = value
				case "width":
					image.Width, _ = strconv.Atoi(value)
				case "height":
					image.Height, _ = strconv.Atoi(value)
				}
			}
		}
		upload := imageUpload.FindStringSubmatch(image.URL)
		if upload == nil || seen[upload[1]] {
			continue
		}
		seen[upload[1]] = true
		image.upload, image.ID = upload[1], upload[1][:8]
		images = append(images, image)
	}
	return images
}

// imageRoom is the largest image fetched.
const imageRoom = 20 << 20

// imageType is what kind of image the bytes are, or "" for anything the page
// should not be handed as one, such as a video or an SVG, which can hold a
// script.
func imageType(raw []byte) string {
	switch kind := http.DetectContentType(raw); kind {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return kind
	}
	return ""
}

// imageHost says an address is one GitHub keeps uploaded images at.
func imageHost(at *url.URL) bool {
	host := at.Hostname()
	return at.Scheme == "https" && (host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com") ||
		(strings.HasPrefix(host, "github-production-user-asset-") && strings.HasSuffix(host, ".s3.amazonaws.com")))
}

var imageClient = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || !imageHost(r.URL) {
			return errors.New("sent somewhere GitHub does not keep images")
		}
		return nil
	},
}

// signedImage is the address an upload can be read at. One in a private
// repository needs a signature, which GitHub puts in the description it
// renders for someone who may see it and which lasts a few minutes. So gh
// asks for the rendered description, and no token is handled here.
func signedImage(rendered string, image pullImage) string {
	for _, found := range imageSource.FindAllStringSubmatch(rendered, -1) {
		if at := html.UnescapeString(found[1]); strings.Contains(at, image.upload) {
			return at
		}
	}
	return image.URL
}

var errNoImage = errors.New("no such screenshot in the description")

// loadImage is one screenshot of a pull request and its type, from the copy
// in store or from GitHub. An upload never changes, so a copy never goes
// out of date.
func loadImage(ctx context.Context, repo Repo, store *Store, pull *Pull, id string) ([]byte, string, error) {
	var image pullImage
	for _, one := range pullImages(pull.Body) {
		if one.ID == id {
			image = one
		}
	}
	if image.ID == "" {
		return nil, "", errNoImage
	}
	file := "image-" + image.upload
	if raw := store.read(file, ""); imageType(raw) != "" {
		return raw, imageType(raw), nil
	}
	rendered, err := run(ctx, "", "gh", "api", "repos/"+repo.Slug()+"/pulls/"+itoa(pull.Number), "-H", "Accept: application/vnd.github.html+json", "--jq", ".body_html")
	if err != nil {
		return nil, "", err
	}
	at, err := url.Parse(signedImage(string(rendered), image))
	if err != nil || !imageHost(at) {
		return nil, "", errNoImage
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil)
	if err != nil {
		return nil, "", errNoImage
	}
	answer, err := imageClient.Do(request)
	if err != nil {
		// The error names the address, signature and all.
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err
		}
		return nil, "", fmt.Errorf("the screenshot could not be fetched: %w", err)
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the screenshot could not be fetched: GitHub answered %d", answer.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(answer.Body, imageRoom+1))
	switch {
	case err != nil:
		return nil, "", fmt.Errorf("the screenshot could not be fetched: %w", err)
	case len(raw) > imageRoom:
		return nil, "", errors.New("the screenshot is too large to show")
	case imageType(raw) == "":
		return nil, "", errors.New("not an image gh hud can show")
	}
	_ = store.write(file, raw)
	return raw, imageType(raw), nil
}
