package main

import (
	"net/http"
	"net/url"
	"sort"
)

const (
	// seriesDetailPreloadPath is the legacy scene-tagged directory route.
	// Upstream no longer serves it: it answers with an HTTP 200 empty body
	// under every signature profile, so it is kept only as a historical
	// reference and is never requested.
	seriesDetailPreloadPath = "/novel/player/multi_video_detail/preload/v1"
	// seriesDetailSinglePath is the single-video detail route. It serves a
	// complete episode directory as well, but with a flat envelope.
	seriesDetailSinglePath = "/novel/player/video_detail/v1/"
	// seriesDetailAppPath is the scene-less multi_video_detail route. It
	// serves a complete episode directory with a nested envelope.
	//
	// Both live routes answer with an HTTP 200 empty body under the V5
	// playback profile: that profile's Medusa envelope carries a flag prefix
	// upstream rejects. The ordinary Passport signature is the one that
	// upstream accepts for the public directory routes, so these paths must
	// never be diverted into the V5 signer.
	seriesDetailAppPath = "/novel/player/multi_video_detail/v1/"
)

// signSeriesDetailPreload signs a public directory request with the V5
// playback primitives. It is retained for the playback-model routes that
// still speak that protocol; the public directory routes do not use it.
func signSeriesDetailPreload(values url.Values, body []byte, stamp int64) (string, http.Header, error) {
	keys := make([]string, 0, len(values)+1)
	for key := range values {
		if key != "_rticket" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	keys = append(keys, "_rticket")
	return signPlaybackV5Keys(values, body, stamp, keys)
}
