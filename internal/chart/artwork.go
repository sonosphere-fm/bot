package chart

import (
	"net/url"
	"regexp"
	"strings"
)

var lastFMImageSize = regexp.MustCompile(`/i/u/(?:\d+(?:x\d+)?|ar0)/`)

// ArtworkURL uses the CDN's thumbnail route instead of downloading originals.
// Unknown hosts retain their URLs because resize parameters are provider-specific.
func ArtworkURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".lastfm.freetls.fastly.net") && u.Hostname() != "lastfm.freetls.fastly.net" {
		return raw
	}
	u.Path = lastFMImageSize.ReplaceAllString(u.Path, "/i/u/300x300/")
	return u.String()
}
